//go:build e2e

package feed

import (
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/feed/feedkit"
)

const life = 14 * 24 * time.Hour

// TestInterestLifecycle (§6.3, §7.2, §14.3, Decision 140 ①): an interest is proposed, accepted by the owner into open
// for 14 days, renewed, expires to done with interest_expired, is revived, stopped, and revived again only by the
// owner. DELO is a delegate key of no Agent (Organize items only, no "Decide for me"); DEL belongs to an Agent whose
// card has "Decide for me" open.
func TestInterestLifecycle(t *testing.T) {
	f := feedkit.Setup(t)
	var p, q string
	renew := func(token string, want int, id string, at time.Time) {
		f.ApaWant(token, want, "item", "update", id, "--spec", feedkit.JS(map[string]any{"focus": "fixtures", "expires_at": at.UTC().Format(time.RFC3339)}), "--reason", "renew")
	}

	f.Step("an Agent proposes an interest; the same title again is duplicate_interest", func(t *testing.T) {
		p = feedkit.IDOf(t, f.ApaWant(f.DELO, 0, "propose", "--kind", "interest", "--title", "Kids Football Club", "--spec", `{"focus":"fixtures"}`).Stdout)
		if it := f.Show(p); it.Phase != "proposed" || it.Kind != "interest" {
			t.Fatalf("proposal = %+v", it)
		}
		r := f.ApaWant(f.DELO, feedkit.ExitConflict, "propose", "--kind", "interest", "--title", "kids  FOOTBALL club")
		if out := r.Stdout + r.Stderr; !strings.Contains(out, "duplicate_interest") || !strings.Contains(out, p) {
			t.Fatalf("duplicate refusal should name the reason and the interest to renew: %s", out)
		}
		if n := len(f.Interests()); n != 1 {
			t.Fatalf("a refused proposal created something: %d interests", n)
		}
	})

	f.Step("an Agent cannot accept without Decide for me (23), nor with it by transition (2)", func(t *testing.T) {
		f.ApaWant(f.DELO, feedkit.ExitTier, "accept", p)
		f.ApaWant(f.DEL, feedkit.ExitUsage, "item", "transition", p, "--to", "open", "--reason", "accept by transition")
		if ph := f.Show(p).Phase; ph != "proposed" {
			t.Fatalf("phase after refused accepts = %s", ph)
		}
	})

	f.Step("the owner accepts: open with spec.expires_at 14 days ahead", func(t *testing.T) {
		f.WebWant("POST", "/items/"+p+"/accept", `{}`, 200)
		it := f.Show(p)
		if it.Phase != "open" || !feedkit.Near(feedkit.Expiry(t, it), f.Now().Add(life)) {
			t.Fatalf("accepted interest: %s, expires %v (now %v)", it.Phase, it.Spec["expires_at"], f.Now())
		}
	})

	f.Step("renewing past 14 days is Decide for me (23); within 14 days it is Organize items", func(t *testing.T) {
		renew(f.DELO, feedkit.ExitTier, p, f.Now().Add(20*24*time.Hour))
		to := f.Now().Add(10 * 24 * time.Hour)
		renew(f.DELO, 0, p, to)
		if got := feedkit.Expiry(t, f.Show(p)); !feedkit.Near(got, to) {
			t.Fatalf("renewed expiry = %v, want %v", got, to)
		}
	})

	f.Step("under Full auto an Agent with Decide for me accepts, listed in Decided for you", func(t *testing.T) {
		f.WebWant("PUT", "/settings/autonomy", `{"preset":"full","rows":{},"supplement":"","reason":"feed e2e"}`, 200)
		q = feedkit.IDOf(t, f.ApaWant(f.DEL, 0, "propose", "--kind", "interest", "--title", "Rust compiler releases").Stdout)
		f.ApaWant(f.DEL, 0, "accept", q)
		if it := f.Show(q); it.Phase != "open" || !feedkit.Near(feedkit.Expiry(t, it), f.Now().Add(life)) {
			t.Fatalf("auto-accepted interest: %+v", it)
		}
		if body := f.WebWant("GET", "/decisions/autonomous", "", 200); !strings.Contains(body, q) {
			t.Fatalf("Decided for you does not list %s: %.800s", q, body)
		}
	})

	f.Step("expiry moves an open interest past spec.expires_at to done (interest_expired)", func(t *testing.T) {
		f.Advance(11 * feedkit.Day)
		f.Until("the interest expires", func() bool { return f.Show(p).Phase == "done" })
		var hit bool
		for _, e := range f.Events(p, "item.phase_changed") {
			hit = hit || e.Reason == "interest_expired" && e.Actor.Type == "system"
		}
		if !hit {
			t.Fatalf("no item.phase_changed with interest_expired by the system on %s", p)
		}
		if ph := f.Show(q).Phase; ph != "open" {
			t.Fatalf("the interest accepted later expired too early: %s", ph)
		}
	})

	f.Step("an Agent revives an expired interest for another 14 days (Organize items)", func(t *testing.T) {
		f.ApaWant(f.DELO, 0, "item", "transition", p, "--to", "open", "--reason", "follow again")
		if it := f.Show(p); it.Phase != "open" || !feedkit.Near(feedkit.Expiry(t, it), f.Now().Add(life)) {
			t.Fatalf("revived interest: %s, expires %v", it.Phase, it.Spec["expires_at"])
		}
		f.ApaWant(f.DELO, feedkit.ExitUsage, "item", "transition", q, "--to", "done", "--reason", "only expiry ends an interest as done")
	})

	f.Step("an Agent stops it; reviving a stopped interest is Decide for me (23); the owner revives it", func(t *testing.T) {
		f.ApaWant(f.DELO, 0, "item", "transition", p, "--to", "dropped", "--reason", "stop following")
		f.ApaWant(f.DELO, feedkit.ExitTier, "item", "transition", p, "--to", "open", "--reason", "revive")
		if ph := f.Show(p).Phase; ph != "dropped" {
			t.Fatalf("phase after a refused revival = %s", ph)
		}
		f.Transition(p, "open", "follow again")
		if it := f.Show(p); it.Phase != "open" || !feedkit.Near(feedkit.Expiry(t, it), f.Now().Add(life)) {
			t.Fatalf("revived by the owner: %s, expires %v", it.Phase, it.Spec["expires_at"])
		}
	})
}
