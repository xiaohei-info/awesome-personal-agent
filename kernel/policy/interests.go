package policy

import (
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// Interests is the policy section interests (§9.3, W30, Decision 140): whether interest discovery runs, and the topics
// that are never proposed and never notified. The feed research material carries the blocked topics (§7.3).
type Interests struct {
	Discover      bool     `json:"discover"`
	BlockedTopics []string `json:"blocked_topics"`
}

// InterestSettings is the effective section: absent reads as discovery on with no blocked topics.
func (p Policy) InterestSettings() Interests {
	if p.Interests == nil {
		return Interests{Discover: true, BlockedTopics: []string{}}
	}
	return p.Interests.Trimmed()
}

// Trimmed is i with its topics trimmed and empty ones dropped (never nil).
func (i Interests) Trimmed() Interests {
	out := Interests{Discover: i.Discover, BlockedTopics: []string{}}
	for _, t := range i.BlockedTopics {
		if t = strings.TrimSpace(t); t != "" {
			out.BlockedTopics = append(out.BlockedTopics, t)
		}
	}
	return out
}

// Blocks reports whether any of texts, normalized (case-folded, whitespace collapsed), equals or contains a blocked
// topic: such an article is published but notified to no one (§7.4 "Feed notices").
func (i Interests) Blocks(texts ...string) bool {
	for _, t := range i.BlockedTopics {
		topic := domain.NormalizeText(t)
		if topic == "" {
			continue
		}
		for _, s := range texts {
			if strings.Contains(domain.NormalizeText(s), topic) {
				return true
			}
		}
	}
	return false
}
