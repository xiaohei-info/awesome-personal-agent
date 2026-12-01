# Product homepage

A single static page that introduces APA to people who have never seen it. English by default, with a Chinese switch.

- `index.html`: the whole page, with inline CSS and JS. No build step, no third-party scripts, fonts or analytics.
- `assets/`: screenshots of the Web console as WebP files.
- `site_test.go`: runs in `go test ./...` and fails if the Chinese text falls out of step with the page, if the page
  loads anything from another origin, or if a referenced image is missing.

## Preview

```bash
python3 -m http.server 8000 --directory site   # then open http://127.0.0.1:8000/
```

Opening `site/index.html` directly from disk also works. Append `?lang=zh` or `?lang=en` to force a language; otherwise
the page uses the visitor's last choice, then the browser language.

## Language

English text lives in the markup. Chinese text lives in the `zh` object at the bottom of `index.html`, keyed by the
`data-i18n` attribute of each element (`data-i18n-alt` for image descriptions, `data-i18n-aria` for labels,
`data-i18n-href` for links that point to the Chinese version of a document). Add or change both together; the test
checks the keys match.

## Screenshots

The screenshots come from a throwaway local instance holding only invented demo data (projects such as "Home
renovation" and "Trail-map app"). They show no real items, names, groups or links. To retake them, start a separate
instance with its own `APA_HOME` and port, add demo data there, and capture at a 1440 × 900 viewport (390 × 844 for the
phone shot). Keep each WebP under about 50 KB.

## Hosting

The directory can be served as is by any static host. Choosing where to host it, and turning hosting on, is up to the
project owner; nothing in this repository publishes it.
