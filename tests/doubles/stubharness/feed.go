package stubharness

import (
	"encoding/json"
	"fmt"
)

// feedInterest is one interest of the feed research material (section interests, main document §7.3).
type feedInterest struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// FeedLink is the article link the feed modes cite for an interest; variant gives the same link in another spelling
// (upper-case host, trailing slash, fragment), which normalizes to the same notice id.
func FeedLink(interest string, variant bool) string {
	if variant {
		return "https://NEWS.example.invalid/" + interest + "/#more"
	}
	return "https://news.example.invalid/" + interest
}

// FeedArticle is the article title the feed modes write for an interest titled title.
func FeedArticle(title string) string { return title + " 新进展" }

// writeFeed reads the interests material, saves the run's files and writes the research result back to the edition:
//
//	feed          every interest checked with one article citing FeedLink; the notice is on the first article
//	              (priority STUB_HARNESS_FEED_PRIORITY, default time_sensitive; STUB_HARNESS_FEED_VARIANT=1 spells
//	              the links differently)
//	feed-unable   every interest in unable, nothing checked
//	feed-invalid  every interest checked, but the articles cite a non-http link (feed_result_invalid: source_not_http)
func writeFeed(e map[string]string, env, args []string, dir, mode string) error {
	m, err := saveRun(e, dir)
	if err != nil {
		return err
	}
	var mat struct {
		Interests []feedInterest `json:"interests"`
	}
	for _, x := range m.Materials {
		if x.Name == "interests" {
			if err := json.Unmarshal([]byte(x.Body), &mat); err != nil {
				return fmt.Errorf("interests material: %w", err)
			}
		}
	}
	if len(mat.Interests) == 0 {
		return fmt.Errorf("feed 需要资料里的 interests 段")
	}
	ids := make([]string, len(mat.Interests))
	for i, in := range mat.Interests {
		ids[i] = in.ID
	}
	if mode == "feed-unable" {
		return writeSpec(e, env, args, dir, map[string]any{"checked": []string{}, "sections": []any{}, "unable": ids}, "stub-harness feed")
	}
	variant := e["STUB_HARNESS_FEED_VARIANT"] == "1"
	sections := make([]map[string]any, len(mat.Interests))
	for i, in := range mat.Interests {
		link := FeedLink(in.ID, variant)
		if mode == "feed-invalid" {
			link = "ftp://news.example.invalid/" + in.ID
		}
		sections[i] = map[string]any{"interest": in.ID, "title": FeedArticle(in.Title), "body": "- 发生了一件事", "sources": []string{link}}
	}
	prio := e["STUB_HARNESS_FEED_PRIORITY"]
	if prio == "" {
		prio = "time_sensitive"
	}
	spec := map[string]any{"checked": ids, "sections": sections, "unable": []string{},
		"notice": map[string]any{"section": sections[0]["title"], "text": "值得一看", "priority": prio, "source": sections[0]["sources"].([]string)[0]}}
	return writeSpec(e, env, args, dir, spec, "stub-harness feed")
}
