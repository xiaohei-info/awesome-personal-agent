package inbound

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/registry"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// sessionEnv sets up a group conversation "Group" with a pending proposal, a waiting item and a long-running open item,
// plus a pending proposal in another conversation. The classifier leaves every question undecided, so the chat endpoint answers.
func sessionEnv(t *testing.T, chatAnswer string) (*env, *spyClassifier, *spyChat) {
	t.Helper()
	cls := &spyClassifier{fn: func(qs []model.Question) model.JudgeResult {
		ans := make([]model.Answer, len(qs))
		for i, q := range qs {
			ans[i] = model.Answer{ID: q.ID, PYes: 0.22, Source: "classifier"}
		}
		return model.JudgeResult{Answers: ans, Healthy: true}
	}}
	chat := &spyChat{fn: func(model.Request) (model.Response, error) {
		raw, _ := json.Marshal(map[string]any{"answer": chatAnswer, "sufficient": true})
		return model.Response{Content: string(raw)}, nil
	}}
	e := setupUnifiedJudgeEnv(t, cls, chat, "", "")
	e.must(registry.CmdRegisterExec, map[string]any{"id": "src_chat", "type": "script", "source_type": "chat", "command": "/bin/true", "schedule": "1m", "timeout": 30})
	at := e.now.Add(-time.Hour)
	for i, x := range []struct {
		subject, title string
		phase          domain.Phase
	}{
		{"Group", "Open relay access for the group", domain.PhaseProposed},
		{"Group", "Wait for the quote", domain.PhaseWaiting},
		{"Group", "Long-running group task", domain.PhaseOpen},
		{"Other", "Another group's proposal", domain.PhaseProposed},
	} {
		var it struct{ ID string }
		_ = json.Unmarshal(e.must("item.create", map[string]any{"kind": "task", "title": x.title, "phase": "open"}), &it)
		switch x.phase {
		case domain.PhaseWaiting:
			e.must("item.transition", map[string]any{"id": it.ID, "to": "waiting", "reason": "wait", "waiting_on": &domain.WaitingOn{Kind: domain.WaitingExternal, Ref: "vendor"}})
		case domain.PhaseProposed:
			e.must("item.transition", map[string]any{"id": it.ID, "to": "proposed", "reason": "proposal"})
		}
		id := "ev_old_" + string(rune('a'+i))
		chatWindow(t, e, id, x.subject, "", at, "seen")
		if err := e.st.Update(bg, func(tx *store.Tx) error {
			_, err := tx.Exec(`UPDATE sources_runner_event SET item = ?, disposition = 'proposed' WHERE id = ?`, it.ID, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return e, cls, chat
}

// pendingWindow records a new, unprocessed window of conversation subject.
func pendingWindow(t *testing.T, e *env, id, subject string) {
	t.Helper()
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		_, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
			occurred_at, correlation_keys, sender, sender_verified, ingested_at) VALUES ('src_chat', ?, ?, 'src_chat', 'r', 'chat.window', ?, '3 new messages', 'owner: it is on', '', ?, '[]', ?, 0, ?)`,
			id, id, subject, e.now.UnixNano(), subject, e.now.UnixNano())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A new window of a conversation that has a pending proposal or a waiting item carries their titles and phases to the
// screening (§9.3): the classifier and the chat endpoint see the same structured input, the batch prefetch asks the same
// question as the per-event judge (one classifier request), and open items or other conversations do not count.
func TestScreeningCarriesSessionItems(t *testing.T) {
	e, cls, chat := sessionEnv(t, "yes")
	pendingWindow(t, e, "ev_new", "Group")
	pendingWindow(t, e, "ev_bob", "Other2")
	if err := e.svc.Process(bg); err != nil {
		t.Fatal(err)
	}
	if len(cls.batches) != 1 {
		t.Fatalf("the prefetch and the per-event judge must share one classifier request, got %d", len(cls.batches))
	}
	var groupIn, otherIn string
	for _, q := range cls.batches[0] {
		in := string(q.Input)
		screen := !strings.HasPrefix(q.Question, "这条来源事件需要今天之内")
		group := strings.Contains(in, `"subject":"Group"`)
		// Only the screening question of the conversation with in-flight items gets the note; the template question stays as shipped.
		if note := strings.Contains(q.Criteria, "session_items"); note != (screen && group) || strings.Contains(q.Question, "session_items") {
			t.Fatalf("session note on the wrong question (screen=%v group=%v): %q / %q", screen, group, q.Question, q.Criteria)
		}
		switch {
		case group:
			groupIn = in
		case strings.Contains(in, `"subject":"Other2"`):
			otherIn = in
		}
	}
	for _, want := range []string{"Open relay access for the group", `"phase":"proposed"`, "Wait for the quote", `"phase":"waiting"`} {
		if !strings.Contains(groupIn, want) {
			t.Fatalf("screening input misses %q: %s", want, groupIn)
		}
	}
	for _, absent := range []string{"Long-running group task", "Another group's proposal", "itm_"} {
		if strings.Contains(groupIn, absent) {
			t.Fatalf("screening input must not carry %q: %s", absent, groupIn)
		}
	}
	if strings.Contains(otherIn, "session_items") {
		t.Fatalf("a conversation without in-flight items carries none: %s", otherIn)
	}
	var sawChat bool
	for _, c := range chat.calls {
		if strings.Contains(c.User, "Open relay access for the group") {
			sawChat = true
		}
	}
	if !sawChat {
		t.Fatal("the chat screening must see the in-flight proposal")
	}
	var got domain.SourceEvent
	_ = e.st.View(bg, func(tx *store.Tx) (err error) { got, err = runner.Event(tx, "ev_new"); return })
	if got.Disposition != domain.DispositionPending || got.Queue != runner.QueueQueued {
		t.Fatalf("the answer to the proposal must be queued: %+v", got)
	}
}

// Item titles summarize source content: when any receiving endpoint is meta-only, they stay out of the screening input,
// whether the meta scope is the local one or the external one of a mixed setup (§14.14).
func TestSessionItemsRespectMetaOnlyScope(t *testing.T) {
	for _, c := range []struct {
		name            string
		local, external string
		externalChat    bool
	}{
		{"local meta", registry.ScopeMeta, "", false},
		{"local full, external chat meta", "full", registry.ScopeMeta, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, cls, chat := sessionEnv(t, "yes")
			if c.externalChat {
				if err := e.st.Update(bg, func(tx *store.Tx) error {
					_, err := policy.Update(tx, owner.Actor, "external chat", func(p *policy.Policy) error {
						p.GenerateEndpoint.Locality = policy.LocalityExternal
						return nil
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			e.outbound("src_chat", c.local, c.external)
			pendingWindow(t, e, "ev_new", "Group")
			if err := e.svc.Process(bg); err != nil {
				t.Fatal(err)
			}
			if len(cls.batches) == 0 {
				t.Fatal("the window must still be screened, only without item titles")
			}
			for _, b := range cls.batches {
				for _, q := range b {
					if strings.Contains(string(q.Input), "session_items") || strings.Contains(q.Criteria, "session_items") {
						t.Fatalf("meta-only scope must not send item titles: %s", q.Input)
					}
				}
			}
			for _, r := range chat.calls {
				if strings.Contains(r.User, "Open relay access for the group") || strings.Contains(r.System, "session_items") {
					t.Fatalf("meta-only scope must not send item titles to the chat endpoint: %s", r.User)
				}
			}
		})
	}
}

// The batch run sees the conversation's in-flight items under the event, with ids to act on, once per conversation,
// and the kernel-appended rule for answering them (§9.3).
func TestBatchPromptListsSessionItems(t *testing.T) {
	e, _, _ := sessionEnv(t, "yes")
	_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{UrgentImmediate: true})
	chatWindow(t, e, "ev_new", "Group", runner.LevelUrgent, e.now, "")
	chatWindow(t, e, "ev_new2", "Group", runner.LevelUrgent, e.now, "")
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(runsDir, latestBatchRun(t, e).Run.ID, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	prompt := string(raw)
	for _, want := range []string{"同会话在途：itm_", "「Open relay access for the group」（阶段 proposed）", "「Wait for the quote」（阶段 waiting）", "apa dismiss <建议 id>"} {
		if !strings.Contains(prompt, want) {
			t.Fatalf("prompt misses %q:\n%s", want, prompt)
		}
	}
	if n := strings.Count(prompt, "Open relay access for the group"); n != 1 {
		t.Fatalf("in-flight items are listed once per conversation, got %d:\n%s", n, prompt)
	}
	for _, absent := range []string{"Long-running group task", "Another group's proposal"} {
		if strings.Contains(prompt, absent) {
			t.Fatalf("prompt must not carry %q:\n%s", absent, prompt)
		}
	}
}
