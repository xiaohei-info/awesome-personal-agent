package policy

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// GET/PUT /settings/interests (B.2, §9.3, W30): a policy without the section reads as discovery on and no blocked
// topics; PUT replaces it as a whole with topics trimmed and empty ones dropped; it is "Change everyday rules and
// reminders" for Agents.
func TestInterestsSettings(t *testing.T) {
	e := setup(t)
	var got struct {
		Interests struct {
			Discover      bool     `json:"discover"`
			BlockedTopics []string `json:"blocked_topics"`
		} `json:"interests"`
	}
	read := func() {
		t.Helper()
		rec := e.do("GET", "/v1/settings/interests", "", e.web)
		if rec.Code != 200 || json.Unmarshal(rec.Body.Bytes(), &got) != nil {
			t.Fatalf("GET: %d %s", rec.Code, rec.Body)
		}
	}
	read()
	if !got.Interests.Discover || got.Interests.BlockedTopics == nil || len(got.Interests.BlockedTopics) != 0 {
		t.Fatalf("defaults: %+v", got)
	}
	if rec := e.do("PUT", "/v1/settings/interests", `{"interests":{"discover":true,"blocked_topics":["  crypto prices ","", "  "]}}`, e.web); rec.Code != 200 {
		t.Fatalf("PUT: %d %s", rec.Code, rec.Body)
	}
	read()
	if !got.Interests.Discover || !slices.Equal(got.Interests.BlockedTopics, []string{"crypto prices"}) {
		t.Fatalf("stored: %+v", got)
	}
	// A null section, a missing discover or an unknown field is 400 and changes nothing: a zero value would turn
	// discovery off.
	if rec := e.do("PUT", "/v1/settings/interests", `{"interests":{"discover":false,"blocked_topics":["x"]}}`, e.web); rec.Code != 200 {
		t.Fatalf("PUT discover off: %d %s", rec.Code, rec.Body)
	}
	for _, body := range []string{`{"interests":null}`, `{"interests":{"blocked_topics":["y"]}}`, `{"interests":{"discover":null,"blocked_topics":["y"]}}`, `{"interests":{"discover":true,"blocked":["x"]}}`} {
		if rec := e.do("PUT", "/v1/settings/interests", body, e.web); rec.Code != 400 || errCode(t, rec) != "invalid_request" {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	read()
	if got.Interests.Discover || !slices.Equal(got.Interests.BlockedTopics, []string{"x"}) {
		t.Fatalf("a refused PUT changed the interests: %+v", got)
	}

	var secret string
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, s, err := e.auth.Issue(tx, auth.Spec{Kind: auth.Delegate, AgentID: "agent_i", Harness: "h"})
		secret = s
		return err
	}); err != nil {
		t.Fatal(err)
	}
	agent := func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+secret) }
	card := func(groups string) {
		t.Helper()
		if rec := e.do("PUT", "/v1/settings/agents/agent_i/card", `{"groups":{`+groups+`},"tool":"read"}`, e.web); rec.Code != 200 {
			t.Fatalf("card: %d %s", rec.Code, rec.Body)
		}
	}
	card(`"view":{}`)
	if rec := e.do("PUT", "/v1/settings/interests", `{"interests":{"discover":false,"blocked_topics":[]}}`, agent); !refused(errCode(t, rec)) {
		t.Fatalf("an Agent without the rules group changed the interests: %d %s", rec.Code, rec.Body)
	}
	card(`"view":{},"rules":{}`)
	if rec := e.do("PUT", "/v1/settings/interests", `{"interests":{"discover":false,"blocked_topics":[]}}`, agent); rec.Code != 200 {
		t.Fatalf("rules group changes the interests: %d %s", rec.Code, rec.Body)
	}
	if _, p := e.current(); p.InterestSettings().Discover || len(p.InterestSettings().BlockedTopics) != 0 {
		t.Fatalf("after the Agent: %+v", p.Interests)
	}
}
