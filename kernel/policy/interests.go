package policy

import "strings"

// Interests is the policy section interests (§9.3, W30, Decision 140): whether interest discovery runs, and the topics
// that are never proposed and never notified. The feed research material carries the blocked topics (§7.3).
type Interests struct {
	Discover      bool     `json:"discover"`
	BlockedTopics []string `json:"blocked_topics"`
}

// InterestSettings is the effective section: absent reads as discovery on with no blocked topics; topics are trimmed
// and empty ones dropped.
func (p Policy) InterestSettings() Interests {
	if p.Interests == nil {
		return Interests{Discover: true, BlockedTopics: []string{}}
	}
	out := Interests{Discover: p.Interests.Discover, BlockedTopics: []string{}}
	for _, t := range p.Interests.BlockedTopics {
		if t = strings.TrimSpace(t); t != "" {
			out.BlockedTopics = append(out.BlockedTopics, t)
		}
	}
	return out
}
