// Package site holds the static product homepage, guides, and SEO/GEO metadata.
// These tests keep every page self-contained, bilingual, and internally consistent.
package site

import (
	"encoding/xml"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/api/version"
)

const siteBaseURL = "https://xiaohei-info.github.io/awesome-personal-agent/"

var (
	reI18nUsed   = regexp.MustCompile(`data-i18n(?:-alt|-aria|-href)?="([^"]+)"`)
	reZhBlock    = regexp.MustCompile(`(?s)const zh = \{(.*?)\n  \};`)
	reI18nZh     = regexp.MustCompile(`"([A-Za-z0-9]+(?:\.[A-Za-z0-9]+)?)": "`)
	reExtSubres  = regexp.MustCompile(`(?i)<(?:script|img|iframe)\b[^>]*\b(?:src|href)="(?:https?:)?//[^"]*"`)
	reExtLinkTag = regexp.MustCompile(`(?i)<link\b[^>]*\bhref="(?:https?:)?//[^"]*"[^>]*>`)
	reRelCanon   = regexp.MustCompile(`(?i)\brel="(?:canonical|alternate)"`)
	reExtCSSURL  = regexp.MustCompile(`(?i)url\((?:'|")?(?:https?:)?//`)
	reLocalSrc   = regexp.MustCompile(`(?:\s)src="([^"]+)"`)
	reLocalHref  = regexp.MustCompile(`(?:\s)href="([^"]+)"`)
	reCanonical  = regexp.MustCompile(`(?i)<link\s+rel="canonical"\s+href="([^"]+)"`)
	reMetaProp   = regexp.MustCompile(`(?i)<meta\s+(?:property|name)="([^"]+)"\s+content="([^"]*)"`)
)

func htmlPages(t *testing.T) []string {
	t.Helper()
	pages := []string{"index.html"}
	matches, err := filepath.Glob(filepath.Join("guides", "*.html"))
	if err != nil {
		t.Fatal(err)
	}
	pages = append(pages, matches...)
	return pages
}

func expectedCanonical(pagePath string) string {
	slash := filepath.ToSlash(pagePath)
	if slash == "index.html" {
		return siteBaseURL
	}
	return siteBaseURL + slash
}

func TestPagesSelfContainedAndBilingual(t *testing.T) {
	for _, p := range htmlPages(t) {
		t.Run(p, func(t *testing.T) {
			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}
			page := string(b)
			dir := filepath.Dir(p)

			// Every translatable key used in the markup has a Chinese entry, and no entry is orphaned.
			used := map[string]bool{}
			for _, m := range reI18nUsed.FindAllStringSubmatch(page, -1) {
				used[m[1]] = true
			}
			zh := map[string]bool{}
			zhBlock := reZhBlock.FindStringSubmatch(page)
			if len(zhBlock) < 2 {
				t.Fatalf("%s: missing const zh = { ... }; block", p)
			}
			for _, m := range reI18nZh.FindAllStringSubmatch(zhBlock[1], -1) {
				zh[m[1]] = true
			}
			for k := range used {
				if !zh[k] {
					t.Errorf("%s: key %q has no Chinese text", p, k)
				}
			}
			for k := range zh {
				if !used[k] {
					t.Errorf("%s: Chinese text %q is not used", p, k)
				}
			}

			// No third-party scripts, styles, fonts or images: pages load only their own files.
			if m := reExtSubres.FindString(page); m != "" {
				t.Errorf("%s: external resource: %s", p, m)
			}
			for _, tag := range reExtLinkTag.FindAllString(page, -1) {
				if !reRelCanon.MatchString(tag) {
					t.Errorf("%s: external link resource: %s", p, tag)
				}
			}
			if m := reExtCSSURL.FindString(page); m != "" {
				t.Errorf("%s: external resource in CSS: %s", p, m)
			}

			// Local assets and internal relative links must exist on disk.
			for _, m := range reLocalSrc.FindAllStringSubmatch(page, -1) {
				target := filepath.Clean(filepath.Join(dir, m[1]))
				if _, err := os.Stat(target); err != nil {
					t.Errorf("%s: missing asset %s (%s)", p, m[1], target)
				}
			}
			for _, m := range reLocalHref.FindAllStringSubmatch(page, -1) {
				href := m[1]
				if strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "https://") ||
					strings.HasPrefix(href, "#") || strings.HasPrefix(href, "mailto:") {
					continue
				}
				cleanHref := strings.SplitN(strings.SplitN(href, "#", 2)[0], "?", 2)[0]
				if cleanHref == "" {
					continue
				}
				target := filepath.Clean(filepath.Join(dir, cleanHref))
				if _, err := os.Stat(target); err != nil {
					t.Errorf("%s: broken internal link %q (%s)", p, href, target)
				}
			}

			// Canonical, Open Graph, and Twitter Card metadata must be present and valid.
			cm := reCanonical.FindStringSubmatch(page)
			if len(cm) < 2 {
				t.Errorf("%s: missing canonical link", p)
			} else if want := expectedCanonical(p); cm[1] != want {
				t.Errorf("%s: canonical = %q, want %q", p, cm[1], want)
			}

			meta := map[string]string{}
			for _, m := range reMetaProp.FindAllStringSubmatch(page, -1) {
				meta[strings.ToLower(m[1])] = m[2]
			}
			for _, key := range []string{
				"description",
				"og:title", "og:description", "og:url", "og:image",
				"twitter:card", "twitter:title", "twitter:description", "twitter:image",
			} {
				if strings.TrimSpace(meta[key]) == "" {
					t.Errorf("%s: missing or empty meta %q", p, key)
				}
			}
			if want := expectedCanonical(p); meta["og:url"] != "" && meta["og:url"] != want {
				t.Errorf("%s: og:url = %q, want %q", p, meta["og:url"], want)
			}
			if ogImg := meta["og:image"]; strings.HasPrefix(ogImg, siteBaseURL) {
				rel := strings.TrimPrefix(ogImg, siteBaseURL)
				if _, err := os.Stat(filepath.FromSlash(rel)); err != nil {
					t.Errorf("%s: og:image target %q missing locally (%v)", p, rel, err)
				}
			} else if ogImg != "" {
				t.Errorf("%s: og:image %q must be hosted under %s", p, ogImg, siteBaseURL)
			}
		})
	}
}

func TestSEOAndGEOArtifacts(t *testing.T) {
	// robots.txt
	robotsBytes, err := os.ReadFile("robots.txt")
	if err != nil {
		t.Fatalf("missing robots.txt: %v", err)
	}
	robots := string(robotsBytes)
	if !strings.Contains(robots, "Allow: /") {
		t.Errorf("robots.txt missing Allow: /")
	}
	if !strings.Contains(robots, "Sitemap: "+siteBaseURL+"sitemap.xml") {
		t.Errorf("robots.txt missing Sitemap directive")
	}

	// sitemap.xml
	type urlEntry struct {
		Loc string `xml:"loc"`
	}
	type urlSet struct {
		URLs []urlEntry `xml:"url"`
	}
	smBytes, err := os.ReadFile("sitemap.xml")
	if err != nil {
		t.Fatalf("missing sitemap.xml: %v", err)
	}
	var sm urlSet
	if err := xml.Unmarshal(smBytes, &sm); err != nil {
		t.Fatalf("invalid sitemap.xml: %v", err)
	}
	inSitemap := map[string]bool{}
	for _, u := range sm.URLs {
		loc := strings.TrimSpace(u.Loc)
		if !strings.HasPrefix(loc, siteBaseURL) {
			t.Errorf("sitemap loc %q outside base URL %s", loc, siteBaseURL)
			continue
		}
		inSitemap[loc] = true
		rel := strings.TrimPrefix(loc, siteBaseURL)
		if rel == "" {
			rel = "index.html"
		}
		if _, err := os.Stat(filepath.FromSlash(rel)); err != nil {
			t.Errorf("sitemap loc %q points to missing file %s", loc, rel)
		}
	}
	for _, p := range htmlPages(t) {
		want := expectedCanonical(p)
		if !inSitemap[want] {
			t.Errorf("HTML page %s (%s) missing from sitemap.xml", p, want)
		}
	}

	// llms.txt
	llmsBytes, err := os.ReadFile("llms.txt")
	if err != nil {
		t.Fatalf("missing llms.txt: %v", err)
	}
	llms := string(llmsBytes)
	if !strings.HasPrefix(llms, "# APA") {
		t.Errorf("llms.txt should start with '# APA'")
	}
	for _, needle := range []string{
		"apa init",
		"apa serve",
		"apa doctor",
		"permission card",
		"guides/multi-agent-decision-queue.html",
		"guides/why-cron-and-chat-logs-fail.html",
		"guides/agent-harness-integration.html",
	} {
		if !strings.Contains(llms, needle) {
			t.Errorf("llms.txt missing expected reference %q", needle)
		}
	}
}

// TestSiteVersionMatchesRelease keeps the version the site advertises equal to api/version.Release,
// so bumping the release without updating the site fails CI.
func TestSiteVersionMatchesRelease(t *testing.T) {
	reDotted := regexp.MustCompile(`\d+(?:\.\d+)+`) // whole dotted runs, so 127.0.0.1 is not a version
	check := func(file string, needles ...string) {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		s := string(b)
		for _, n := range needles {
			if !strings.Contains(s, n) {
				t.Errorf("%s: missing %q (release %s)", file, n, version.Release)
			}
		}
		if file == "llms.txt" {
			for _, v := range reDotted.FindAllString(s, -1) {
				if strings.Count(v, ".") == 2 && v != version.Release {
					t.Errorf("llms.txt: stale version %s, want %s", v, version.Release)
				}
			}
		}
	}
	r := version.Release
	check("llms.txt", "Current version: v"+r, "## Quickstart (v"+r+")", "apa-"+r+"-darwin-arm64.tar.gz")
	check("index.html", `"softwareVersion": "`+r+`"`, "Version "+r+" ·", `"`+r+` 版 ·`)
}
