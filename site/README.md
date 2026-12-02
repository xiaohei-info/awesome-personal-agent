# Product homepage

A single static page that introduces APA to people who have never seen it. English by default, with a Chinese switch.

The page tells one story: a day with a personal Agent, then how it works (data sources, processing, Agent harnesses),
what you see (the workbench pages), search and knowledge, trust, and two calls to action (start using it, build a
plugin).

- `index.html`: the whole homepage, with inline CSS and JS. No build step, no third-party scripts, fonts or analytics.
- `guides/`: bilingual long-form scenario and comparison pages sharing the same paper-and-ink design tokens and language switch.
- `robots.txt`, `sitemap.xml`, `llms.txt`: crawler, sitemap, and LLM-readable project overview served at the site root.
- `assets/`: screenshots of the Web console as WebP files, the social preview card (`og-card.png`, 1200×630), and the favicon (`favicon.svg`, the Keystone mark; it follows the browser's light or dark scheme).
- `site_test.go`: runs in `go test ./...` and fails if Chinese text falls out of step on any page, if a page loads third-party subresources, if a referenced asset or internal link is missing, or if `robots.txt`, `sitemap.xml`, `llms.txt`, canonical links, or Open Graph / Twitter metadata drift.

## Preview

```bash
python3 -m http.server 8000 --directory site   # then open http://127.0.0.1:8000/
```

Opening `site/index.html` directly from disk also works. Append `?lang=zh` or `?lang=en` to force a language; otherwise
the page uses the visitor's last choice, then English. The browser language is not consulted, so crawlers and
first-time visitors always get the English page.

## Language

English text lives in the markup. Chinese text lives in the `zh` object at the bottom of `index.html`, keyed by the
`data-i18n` attribute of each element (`data-i18n-alt` for image descriptions, `data-i18n-aria` for labels,
`data-i18n-href` for links that point to the Chinese version of a document). Add or change both together; the test
checks the keys match.

## Screenshots

The screenshots come from a throwaway local instance holding only invented demo data: a persona with a side project
("Trail-map app"), a kitchen renovation and a household, four demo sources (mail, calendar, a code repository and a
family group chat fed by a short script), three proposals, and exactly three things to decide: two questions and one
handed-off fix waiting for review. The same data backs the screenshots in `docs/screenshots/` used by the README, and the
story on the page and in the README follows it, so change them together. They show no real items, names, groups or
links. To retake them, start a separate instance with its own `APA_HOME` and port (the CLI reads its key only from
that `APA_HOME`), add demo data there, and capture at a 1440 × 900 viewport (390 × 844 for the phone shot). A
test-clock build (`go build -tags apa_testclock`) lets the times on screen match the story. In-page screenshots are
cropped to the main panel. Keep each WebP under about 65 KB.

## Hosting

GitHub Pages serves this directory as is at <https://xiaohei-info.github.io/awesome-personal-agent/>. The `pages`
workflow (`.github/workflows/pages.yml`) publishes it when `site/` changes on `main`, or when started by hand; it has
no build step. Any other static host can serve the directory the same way.
