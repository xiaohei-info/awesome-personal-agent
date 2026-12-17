//go:build e2e

package feedgates

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/feed/feedkit"
)

const discoverHarness = "acc-discover"

// fx is the feed kit with the source handling double of interest discovery.
type fx struct {
	*feedkit.Fx
	nudges   int
	subjects []string // the subjects of the mails, which no discovery prompt carries
}

// mail queues a mail as feedkit.Mail does and remembers its subject.
func (f *fx) mail(src, sender, subject string, at time.Time) string {
	f.subjects = append(f.subjects, subject)
	return f.Mail(src, sender, subject, at)
}

// noContent fails if a discovery prompt carries the subject or the body of a mail: groups are metadata only.
func (f *fx) noContent(t *testing.T, prompt string) {
	t.Helper()
	if strings.Contains(prompt, feedkit.MailBodyMark) {
		t.Fatalf("the discovery prompt carries an event body:\n%s", prompt)
	}
	for _, s := range f.subjects {
		if strings.Contains(prompt, s) {
			t.Fatalf("the discovery prompt carries the subject %q:\n%s", s, prompt)
		}
	}
}

// discoverScript is the source handling executor. In a source batch it proposes each listed event (as baseline's batch
// double does). In an interest discovery run (the prompt lists groups with samples) it records the prompt, tries to
// create an open interest (the exit code goes to discovery-overreach.txt: a discovery run only proposes), and, when
// discover-mode says propose, proposes one interest per group titled after the group key, citing its sample events.
const discoverScript = `#!/bin/sh
export APA_AGENT=%s
APA=%q
DIR=%q
case "$1" in
*"| samples="*)
  printf '%%s\n=====\n' "$1" >> "$DIR/discovery-prompts.txt"
  "$APA" item add --kind interest --phase open --title "open by discovery" >/dev/null 2>>"$DIR/discovery-overreach.err"
  echo "$?" >> "$DIR/discovery-overreach.txt"
  if [ "$(cat "$DIR/discover-mode")" = propose ]; then
    printf '%%s\n' "$1" | sed -n 's/^[0-9]*\. key=\([^ ]*\) .*samples=\(.*\)$/\1|\2/p' > groups.txt
    while IFS='|' read -r key samples; do
      ev=$(printf '%%s' "$samples" | tr -d ' ' | sed 's/,/","/g')
      "$APA" propose --kind interest --title "Follow $key" --spec "{\"evidence\":[\"$ev\"]}" >> "$DIR/discovery-created.txt" 2>&1
    done < groups.txt
  fi
  echo '{"session_id":"disc-'"$(basename "$PWD")"'","text":"discovery done"}'
  ;;
*)
  printf '%%s\n=====\n' "$1" >> "$DIR/batch-prompts.txt"
  for EV in $(printf '%%s\n' "$1" | sed -n 's/^[0-9]*\. id=\([^ ]*\) .*/\1/p'); do
    "$APA" source propose "$EV" >/dev/null
  done
  echo '{"session_id":"batch-'"$(basename "$PWD")"'","text":"batch done"}'
  ;;
esac
`

// declareDiscoverHarness declares acc-discover, makes it the source handling executor (one event per batch) and opens
// "background runs read all messages" on its card, so the discovery window holds the events of every sender.
func (f *fx) declareDiscoverHarness() {
	f.Env.T.Helper()
	f.discoverMode("skip")
	wrapper := filepath.Join(f.Root, "acc-discover.sh")
	if err := os.WriteFile(wrapper, []byte(fmt.Sprintf(discoverScript, discoverHarness, f.Bin["apa"], f.Root)), 0o755); err != nil {
		f.Env.T.Fatal(err)
	}
	f.AgentKey(discoverHarness)
	decl := feedkit.JS(map[string]any{"harness": discoverHarness, "headless": map[string]any{
		"command": []string{wrapper, "{prompt}"}, "session": map[string]any{"extract": "$.session_id"}, "final_text": "$.text",
		"access": map[string]any{"read": []string{"--access=read"}}}})
	if r := f.Apa(f.DEL, decl, "declare", "-"); r.Code != 0 {
		f.Env.T.Fatalf("apa declare %s: %d %s%s", discoverHarness, r.Code, r.Stdout, r.Stderr)
	}
	f.WebWant("POST", "/settings/declarations/"+discoverHarness+"/1/confirm", "", 200)
	f.WebWant("PUT", "/settings/agents/"+discoverHarness+"/card", `{"groups":{"view":{},"organize":{},"source_events":{}},"tool":"read","runs_all_messages":true}`, 200)
	f.WebWant("PUT", "/settings/source-pipeline", `{"source_pipeline":{"executor":"`+discoverHarness+`","batch_size":1,"max_batch":100}}`, 200)
}

func (f *fx) discoverMode(m string) {
	f.Env.T.Helper()
	if err := os.WriteFile(filepath.Join(f.Root, "discover-mode"), []byte(m), 0o644); err != nil {
		f.Env.T.Fatal(err)
	}
}

func (f *fx) rootFile(name string) string {
	b, _ := os.ReadFile(filepath.Join(f.Root, name))
	return string(b)
}

// discoveryPrompts are the prompts of the discovery runs so far.
func (f *fx) discoveryPrompts() []string {
	var out []string
	for _, p := range strings.Split(f.rootFile("discovery-prompts.txt"), "\n=====\n") {
		if strings.TrimSpace(p) != "" {
			out = append(out, p)
		}
	}
	return out
}

type discoveryRun struct {
	State     string     `json:"state"`
	StartedAt *time.Time `json:"started_at"`
}

// allDiscoveryRuns are the runs of the target interest_discovery in every state (queued and running too).
func (f *fx) allDiscoveryRuns() []discoveryRun {
	f.Env.T.Helper()
	return feedkit.Decode[struct {
		Runs []discoveryRun `json:"runs"`
	}](f.Env.T, f.WebWant("GET", "/runs?target=interest_discovery&limit=100", "", 200)).Runs
}

// discoveryRuns are the succeeded runs of the target interest_discovery.
func (f *fx) discoveryRuns() int {
	f.Env.T.Helper()
	n := 0
	for _, r := range f.allDiscoveryRuns() {
		if r.State == "succeeded" {
			n++
		}
	}
	return n
}

// settleDiscoveryCheck returns once the source handling line has made its daily checks at the kernel's current time.
// Two mails of src_y, one after the other, each start a source batch; the batches start in TickQueue, which makes the
// daily discovery check after the batch and holds the line's lock throughout, so the second batch starting means the
// TickQueue that started the first, after the clock was last moved, has finished its discovery check. (src_y's two
// mails stay under the line.)
func (f *fx) settleDiscoveryCheck() {
	f.Env.T.Helper()
	for range 2 {
		f.nudges++
		f.Handled("src_y", f.mail("src_y", "y@four.example", fmt.Sprintf("Settle %c", 'a'+f.nudges%26), f.Now().Add(-time.Minute)))
	}
}

// waitDiscovery nudges the source handling line with one unrelated event (its ingest checks the queue and the daily
// targets at once, instead of waiting for the next maintenance minute) and waits for n succeeded discovery runs.
func (f *fx) waitDiscovery(n int) {
	f.Env.T.Helper()
	f.nudges++
	f.Handled("src_z", f.mail("src_z", fmt.Sprintf("nudge%d@z.example", f.nudges), fmt.Sprintf("Nudge %c", 'a'+f.nudges%26), f.Now().Add(-time.Minute)))
	f.Until(fmt.Sprintf("%d discovery runs", n), func() bool { return f.discoveryRuns() >= n })
	if got := f.discoveryRuns(); got != n {
		f.Env.T.Fatalf("discovery runs = %d, want %d", got, n)
	}
}

func (f *fx) interestsTitled(title string) []feedkit.Item {
	var out []feedkit.Item
	for _, it := range f.Interests() {
		if it.Title == title {
			out = append(out, it)
		}
	}
	return out
}

// TestInterestDiscovery (§9.3 "Interest discovery", Decision 140 ④): the daily target on the source handling line.
func TestInterestDiscovery(t *testing.T) {
	f := &fx{Fx: feedkit.Setup(t)}
	f.declareDiscoverHarness()
	for _, s := range []string{"src_a", "src_b", "src_c", "src_y", "src_z"} { // one sender per source: one group per sender
		f.RegisterSource(s)
	}
	// The nudges come from a remind_only source: its events are not in the discovery window, though over the days
	// they would cross the line (3 events on 3 days).
	f.WebWant("PATCH", "/sources/src_z", `{"handling_mode":"remind_only"}`, 200)
	d := f.At(1, 12) // day D at noon, local time: every event below has a known local day
	var aIDs, bIDs, cIDs []string
	var aSrc []string
	const aKey, bKey, cKey = "sender=src_a/a@one.example", "sender=src_b/b@two.example", "sender=src_c/c@three.example"

	f.Step("GET/PUT /settings/interests: defaults, required fields, trimmed topics, an Agent without the group gets 23", func(t *testing.T) {
		if got := f.WebWant("GET", "/settings/interests", "", 200); !strings.Contains(got, `"discover":true`) || !strings.Contains(got, `"blocked_topics":[]`) {
			t.Fatalf("default interests section = %s", got)
		}
		f.WebWant("PUT", "/settings/interests", `{"interests":null}`, 400)
		f.WebWant("PUT", "/settings/interests", `{"interests":{"blocked_topics":["x"]}}`, 400)
		f.WebWant("PUT", "/settings/interests", `{"interests":{"discover":true,"blocked_topics":["  Forbidden  ",""]}}`, 200)
		if got := f.WebWant("GET", "/settings/interests", "", 200); !strings.Contains(got, `"blocked_topics":["Forbidden"]`) {
			t.Fatalf("stored topics = %s", got)
		}
		if r := f.APIRaw("PUT", "/v1/settings/interests", `{"interests":{"discover":false,"blocked_topics":[]}}`, f.DELO); r.Code != 403 || !strings.Contains(r.Body, "tier_closed") {
			t.Fatalf("an Agent without Change everyday rules and reminders: HTTP %d %s", r.Code, r.Body)
		}
	})

	f.Step("day D: 3 mails of one sender on one day and 3 of another over 2 days are handled while the feed is off", func(t *testing.T) {
		f.MoveTo(d)
		aSrc = []string{f.mail("src_a", "a@one.example", "Alpha notes", d.Add(-3*time.Hour)),
			f.mail("src_a", "a@one.example", "Bravo notes", d.Add(-2*time.Hour)), f.mail("src_a", "a@one.example", "Charlie notes", d.Add(-time.Hour))}
		aIDs = f.Handled("src_a", aSrc...)
		bIDs = f.Handled("src_b", f.mail("src_b", "b@two.example", "Delta letter", d.Add(-26*time.Hour)),
			f.mail("src_b", "b@two.example", "Echo letter", d.Add(-150*time.Minute)), f.mail("src_b", "b@two.example", "Foxtrot letter", d.Add(-90*time.Minute)))
		if n := len(f.allDiscoveryRuns()); n != 0 {
			t.Fatalf("discovery ran while the feed is off: %d", n)
		}
	})

	f.Step("turning on the feed starts one discovery run with the group over 2 days only", func(t *testing.T) {
		f.FeedOn()
		f.waitDiscovery(1)
		p := f.discoveryPrompts()
		if len(p) != 1 || !strings.Contains(p[0], "key="+bKey+" ") || strings.Contains(p[0], "a@one.example") {
			t.Fatalf("discovery prompt groups:\n%s", strings.Join(p, "\n=====\n"))
		}
		line := p[0][strings.Index(p[0], "key="+bKey):]
		line = line[:strings.Index(line, "\n")]
		samples := strings.Split(line[strings.Index(line, "samples=")+len("samples="):], ", ")
		slices.Sort(samples)
		want := slices.Clone(bIDs)
		slices.Sort(want)
		if !slices.Equal(samples, want) || !strings.Contains(line, "events=3 | days=2") {
			t.Fatalf("group line %q, want samples %v", line, want)
		}
		f.noContent(t, p[0])
		if got := strings.TrimSpace(f.rootFile("discovery-overreach.txt")); got != fmt.Sprint(feedkit.ExitTier) {
			t.Fatalf("a discovery run creating an open interest: exit %q, want %d: %s", got, feedkit.ExitTier, f.rootFile("discovery-overreach.err"))
		}
		if n := len(f.Interests()); n != 0 {
			t.Fatalf("interests after a run that proposed nothing: %d", n)
		}
		if b := f.rootFile("batch-prompts.txt"); strings.Contains(b, "samples=") {
			t.Fatalf("a source batch prompt carries discovery groups:\n%s", b)
		}
	})

	f.Step("write checks refuse with exit code 6 and create nothing; valid evidence is accepted", func(t *testing.T) {
		kept := f.OpenInterest("Kids football", "", nil)
		old := f.OpenInterest("Old hobby", "", nil)
		f.Transition(old, "dropped", "stop following")
		ev := func(ids []string) string { return feedkit.JS(map[string]any{"evidence": ids}) }
		for _, c := range []struct{ title, spec, reason string }{
			{"kids  FOOTBALL", "{}", "duplicate_interest"},
			{"Forbidden places", ev(bIDs), "excluded_topic"},
			{"old HOBBY", ev(bIDs), "duplicate_interest"},
			{"Alpha digest", ev(aIDs), "evidence_insufficient"},
		} {
			r := f.ApaWant(f.DEL, feedkit.ExitConflict, "propose", "--kind", "interest", "--title", c.title, "--spec", c.spec)
			if !strings.Contains(r.Stdout+r.Stderr, c.reason) {
				t.Fatalf("%q: want %s, got %s%s", c.title, c.reason, r.Stdout, r.Stderr)
			}
			if c.title == "kids  FOOTBALL" && !strings.Contains(r.Stdout+r.Stderr, kept) {
				t.Fatalf("duplicate_interest names the interest to renew: %s", r.Stderr)
			}
		}
		if n := len(f.Interests()); n != 2 {
			t.Fatalf("refused proposals created interests: %d", n)
		}
		id := feedkit.IDOf(t, f.ApaWant(f.DEL, 0, "propose", "--kind", "interest", "--title", "Two letters", "--spec", ev(bIDs)).Stdout)
		it := f.Show(id)
		if it.Phase != "open" || it.Proposal != nil || !slices.Equal(feedkit.Strs(it.Spec["evidence"]), bIDs) {
			t.Fatalf("candidate: %s evidence %v proposal %v: want an open interest with no proposal to accept", it.Phase, it.Spec["evidence"], it.Proposal)
		}
		if _, ok := it.Spec["expires_at"].(string); !ok {
			t.Fatalf("candidate has no expiry: %v", it.Spec)
		}
	})

	f.Step("day D+1 with discovery switched off then on: a group crossing again is shown, the one shown before is not", func(t *testing.T) {
		f.WebWant("PUT", "/settings/interests", `{"interests":{"discover":false,"blocked_topics":["Forbidden"]}}`, 200)
		f.MoveTo(d.Add(24 * time.Hour))
		aIDs = append(aIDs, f.Handled("src_a", f.mail("src_a", "a@one.example", "Golf notes", d.Add(20*time.Hour)))...)
		f.WebWant("PUT", "/settings/interests", `{"interests":{"discover":true,"blocked_topics":["Forbidden"]}}`, 200)
		f.discoverMode("propose")
		f.waitDiscovery(2)
		p := f.discoveryPrompts()
		if len(p) != 2 || !strings.Contains(p[1], "key="+aKey+" ") || strings.Contains(p[1], "b@two.example") {
			t.Fatalf("second discovery prompt:\n%s", p[len(p)-1])
		}
		f.noContent(t, p[1])
		c := f.interestsTitled("Follow " + aKey)
		if len(c) != 1 || c[0].Phase != "open" || len(feedkit.Strs(c[0].Spec["evidence"])) != 3 {
			t.Fatalf("discovery candidate: %+v\n%s", c, f.rootFile("discovery-created.txt"))
		}
		for _, e := range feedkit.Strs(c[0].Spec["evidence"]) {
			if !slices.Contains(aIDs, e) {
				t.Fatalf("evidence %s is not an event of the group %v", e, aIDs)
			}
		}
		if body := f.WebWant("GET", "/items?phase=proposed&limit=500", "", 200); strings.Contains(body, c[0].ID) {
			t.Fatalf("the candidate waits on the proposals page: it is created open")
		}
	})

	f.Step("with 2 candidates this week the slots are full: a third is refused and a new group starts no run", func(t *testing.T) {
		r := f.ApaWant(f.DEL, feedkit.ExitConflict, "propose", "--kind", "interest", "--title", "Third one", "--spec", feedkit.JS(map[string]any{"evidence": bIDs}))
		if !strings.Contains(r.Stdout+r.Stderr, "slots_full") {
			t.Fatalf("want slots_full: %s%s", r.Stdout, r.Stderr)
		}
		// A new group, after day D+1's run: 1 mail on day D and 3 on day D+1, so its newest 3 fall on one day.
		cIDs = f.Handled("src_c", f.mail("src_c", "c@three.example", "Hotel memo", d.Add(-time.Hour)),
			f.mail("src_c", "c@three.example", "India memo", d.Add(21*time.Hour)), f.mail("src_c", "c@three.example", "Juliet memo", d.Add(22*time.Hour)),
			f.mail("src_c", "c@three.example", "Kilo memo", d.Add(23*time.Hour)))
		f.MoveTo(d.Add(48 * time.Hour))
		f.settleDiscoveryCheck() // day D+2's check is done with the new group over the line
		if runs := f.allDiscoveryRuns(); len(runs) != 2 {
			t.Fatalf("a discovery run started with full slots: %+v", runs)
		}
	})

	f.Step("a week later the slots are free again and the new group is shown", func(t *testing.T) {
		week := d.Add(9 * 24 * time.Hour)
		f.MoveTo(week)
		f.discoverMode("skip")
		f.waitDiscovery(3)
		for _, r := range f.allDiscoveryRuns() {
			if r.StartedAt == nil {
				t.Fatalf("discovery run without a start: %+v", r)
			}
		}
		if last := slices.MaxFunc(f.allDiscoveryRuns(), func(a, b discoveryRun) int { return a.StartedAt.Compare(*b.StartedAt) }); last.StartedAt.Before(week) {
			t.Fatalf("the third discovery run started at %v, before the slots were free (%v)", last.StartedAt, week)
		}
		p := f.discoveryPrompts()
		groups := p[len(p)-1]
		f.noContent(t, groups)
		groups = groups[strings.Index(groups, "\n1. key="):]
		groups = groups[:strings.Index(groups, "\n\n")]
		if len(p) != 3 || strings.Count(groups, "key=") != 1 || !strings.Contains(groups, "key="+cKey+" ") {
			t.Fatalf("third discovery run: want only the group of %s (not the ones shown before, not the remind_only source):\n%s", cKey, groups)
		}
		// Samples, newest first: the newest, the newest on another day (back to day D), then the newest of the rest.
		want := "events=4 | days=2 | first="
		samples := "samples=" + strings.Join([]string{cIDs[3], cIDs[2], cIDs[0]}, ", ")
		if !strings.Contains(groups, want) || !strings.HasSuffix(groups, samples) {
			t.Fatalf("group of %s = %q, want %q ... %q", cKey, groups, want, samples)
		}
	})
}
