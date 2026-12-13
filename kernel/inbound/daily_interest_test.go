package inbound

import (
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/proc"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// dailyInterestEnv ingests conversation windows through the real pipeline on two days (three of the owner's, and
// three of a session APA itself ran), then starts the daily review so ClaimAllDaily takes the owner's windows.
// The windows claimed are w1..w3; own1..own3 were ignored as OwnRunReason before queueing.
func dailyInterestEnv(t *testing.T) *discEnv {
	t.Helper()
	d := newDiscEnv(t)
	for i, name := range []string{"w1", "w2", "w3", "own1", "own2", "own3"} {
		day := time.Duration(i % 3 / 2) // first two on day 1, third on day 2, same for own
		d.now = d.day.Add(day*24*time.Hour + time.Duration(9+i%2)*time.Hour)
		ingestOne(t, d.env, "src_chats", "conversation", name, domain.ConversationWindow, "chat "+name)
		session := "sess-owner"
		if i >= 3 {
			session = "sess-apa"
		}
		headers(t, d.env, name, `{"Session-Id":"`+session+`"}`)
	}
	if err := d.st.Update(bg, func(tx *store.Tx) error {
		r, err := proc.Enqueue(tx, proc.Request{Run: domain.Run{Category: domain.RunBackground, Target: "itm_x", TimeoutSec: 60},
			Spec: proc.Spec{Command: []string{"true"}}}, d.now)
		if err != nil {
			return err
		}
		return proc.SetSession(tx, r.ID, "sess-apa")
	}); err != nil {
		t.Fatal(err)
	}
	d.now = d.day.Add(24*time.Hour + 12*time.Hour)
	if err := d.svc.Process(bg); err != nil {
		t.Fatal(err)
	}
	if n, err := d.svc.RunDailyNow(bg); err != nil || n != 3 {
		t.Fatalf("RunDailyNow claimed %d windows: %v", n, err)
	}
	return d
}

// The daily review proposes interest candidates from the windows it claimed: the evidence check accepts them while
// the review still holds them (pending) and after it ignored them (nothing to do), but never a window the pipeline
// ignored before queueing as an APA run's own session (§9.3).
func TestDailyReviewCitesClaimedWindowsAsInterestEvidence(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		d := dailyInterestEnv(t)
		if err := d.propose(discoveryRun, "Topic a", "w1", "w2", "w3"); err != nil {
			t.Fatalf("claimed pending windows as evidence: %v", err)
		}
	})
	t.Run("ignored by the review", func(t *testing.T) {
		d := dailyInterestEnv(t)
		for _, id := range []string{"w1", "w2", "w3"} {
			if _, err := d.do(discoveryRun, CmdIgnoreUnjudged, "", map[string]any{"event": id, "reason": "nothing to do"}); err != nil {
				t.Fatalf("ignore %s: %v", id, err)
			}
		}
		if err := d.propose(discoveryRun, "Topic b", "w1", "w2", "w3"); err != nil {
			t.Fatalf("claimed windows ignored by the review as evidence: %v", err)
		}
	})
	t.Run("own run windows stay out", func(t *testing.T) {
		d := dailyInterestEnv(t)
		for _, ids := range [][]string{{"own1", "own2", "own3"}, {"w1", "w2", "own3"}} {
			if r, _ := refusal(d.propose(discoveryRun, "Topic c", ids...)); r != domain.ReasonEvidenceInsufficient {
				t.Fatalf("evidence %v: refusal %q, want %q", ids, r, domain.ReasonEvidenceInsufficient)
			}
		}
	})
}
