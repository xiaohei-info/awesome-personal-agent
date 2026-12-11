package inbound

import (
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

// from_owner (W29, §9.3) matches the owner only for a verified sender among the identifiers the source declares; an
// unverified or unknown sender never matches from_owner: true.
func TestFromOwnerCondition(t *testing.T) {
	s := &Service{o: Options{OwnerIDs: func(domain.Source) []string { return []string{"me"} }}}
	src := domain.Source{ID: "gh"}
	for _, c := range []struct {
		ev   domain.SourceEvent
		want bool
	}{
		{domain.SourceEvent{Sender: "me", SenderVerified: true}, true},
		{domain.SourceEvent{Sender: "me"}, false},
		{domain.SourceEvent{Sender: "bob", SenderVerified: true}, false},
		{domain.SourceEvent{}, false},
	} {
		owner := s.fromOwner(src, c.ev)
		for _, want := range []bool{true, false} {
			got, err := matchFlat(map[string]any{"from_owner": want}, src, c.ev, owner)
			if err != nil || got != (owner == want) || owner != c.want {
				t.Errorf("%+v from_owner=%v: matched %v (owner %v), want owner %v", c.ev, want, got, owner, c.want)
			}
		}
	}
}
