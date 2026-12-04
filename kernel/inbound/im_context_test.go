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

// chatMessage records one message of a chat source that emits an event per message: it carries correlation keys and
// its own sender. disp is its disposition; a pending message with a queue level is queued.
func chatMessage(t *testing.T, e *env, id, subject, sender, detail string, keys []string, at time.Time, disp, level string) {
	t.Helper()
	k, _ := json.Marshal(keys)
	if err := e.st.Update(bg, func(tx *store.Tx) error {
		if _, err := tx.Exec(`INSERT INTO sources_runner_event (dedupe_domain, event_id, id, source_id, run_id, type, subject, summary, detail, link,
			occurred_at, correlation_keys, sender, sender_verified, ingested_at, disposition) VALUES ('src_chat', ?, ?, 'src_chat', 'r', 'chat.message', ?, ?, ?, '', ?, ?, ?, 1, ?, ?)`,
			id, id, subject, sender+": "+detail, detail, at.UnixNano(), string(k), sender, at.UnixNano(), disp); err != nil {
			return err
		}
		if level == "" {
			return nil
		}
		return runner.Enqueue(tx, id, level)
	}); err != nil {
		t.Fatal(err)
	}
}

// screenQuestions picks question 1 and question 2 of the event sent by sender out of the classifier batches.
func screenQuestions(t *testing.T, cls *spyClassifier, sender string) (q1, q2 model.Question) {
	t.Helper()
	var n int
	for _, b := range cls.batches {
		for _, q := range b {
			if !strings.Contains(string(q.Input), `"sender":"`+sender+`"`) {
				continue
			}
			n++
			if isUrgentQuestion(q) {
				q2 = q
			} else {
				q1 = q
			}
		}
	}
	if q1.Question == "" || q2.Question == "" {
		t.Fatalf("the event of %s was not asked both questions (%d found): %+v", sender, n, cls.batches)
	}
	return q1, q2
}

// A direct mention (chat.mention) hits the built-in chat-mention rule (then: proposed, urgent: true): it is queued as
// urgent without a single model request, also while the owner has paused the models; an ordinary message of the same
// source in the same round is left unjudged as paused (§9.3).
func TestChatMentionQueuesUrgentWithoutModel(t *testing.T) {
	cls := &spyClassifier{fn: func(qs []model.Question) model.JudgeResult {
		t.Errorf("no model may be asked: %d questions", len(qs))
		return model.JudgeResult{Healthy: true}
	}}
	e := setupUnifiedJudgeEnv(t, cls, nil, "", "")
	e.setPaused(true)
	ingestOne(t, e, "src_chat", "chat", "ev_at", "chat.mention", "@helper fixed")
	ingestOne(t, e, "src_chat", "chat", "ev_msg", "chat.message", "lunch?")
	if err := e.svc.Process(bg); err != nil {
		t.Fatal(err)
	}
	var at, msg domain.SourceEvent
	_ = e.st.View(bg, func(tx *store.Tx) (err error) {
		if at, err = runner.Event(tx, "ev_at"); err != nil {
			return err
		}
		msg, err = runner.Event(tx, "ev_msg")
		return err
	})
	if at.Disposition != domain.DispositionPending || at.Queue != runner.QueueQueued || at.QueueLevel != runner.LevelUrgent {
		t.Fatalf("a direct mention is queued urgent: %+v", at)
	}
	if es := e.eventsOf("ev_at"); len(es) == 0 || !strings.Contains(lastReason(es), "rule inbound-triage/source_rules/chat-mention queued urgent") {
		t.Fatalf("the disposition names the rule: %+v", es)
	}
	if msg.Disposition != domain.DispositionUnjudged || msg.UnjudgedReason != domain.UnjudgedModelsPaused {
		t.Fatalf("an ordinary message still needs the judge: %+v", msg)
	}
	if len(cls.batches) != 0 {
		t.Fatalf("models were asked: %d batches", len(cls.batches))
	}
}

// A message of a per-message chat source carries correlation keys and its own sender; the chat's in-flight items still
// travel with it (§9.3): the conversation of a chat source is the chat named by subject, whoever answers in it. The
// batch run lists them under the event as well.
func TestChatSessionItemsIgnoreKeysAndSender(t *testing.T) {
	e, cls, _ := sessionEnv(t, "yes")
	chatMessage(t, e, "ev_bob", "Group", "ou_bob", "it is on", []string{"k:msg:9"}, e.now, "pending", "")
	if err := e.svc.Process(bg); err != nil {
		t.Fatal(err)
	}
	q1, q2 := screenQuestions(t, cls, "ou_bob")
	for _, q := range []model.Question{q1, q2} {
		in := string(q.Input)
		if !strings.Contains(in, "Open relay access for the group") || !strings.Contains(in, "Wait for the quote") || strings.Contains(in, "Another group's proposal") {
			t.Fatalf("a keyed message of the chat carries its in-flight items: %s", in)
		}
	}
	if !strings.Contains(q1.Criteria, "session_items") {
		t.Fatalf("question 1 gets the session note: %q", q1.Criteria)
	}

	_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{UrgentImmediate: true})
	chatMessage(t, e, "ev_carol", "Group", "ou_carol", "done", []string{"k:msg:10"}, e.now, "pending", runner.LevelUrgent)
	if err := e.svc.TickQueue(bg); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(runsDir, latestBatchRun(t, e).Run.ID, "prompt.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "「Open relay access for the group」（阶段 proposed）") {
		t.Fatalf("the batch prompt lists the chat's in-flight items for a keyed message:\n%s", raw)
	}
}

// A reply that did not attach to an item (the original message became none) carries the message it continues as
// reply_to, with a note on question 1 not to drop a short answer; question 2 gets no note. When an endpoint gets only
// meta, neither the replied-to text nor the note is sent (§14.14).
func TestReplyCarriesRepliedToMessage(t *testing.T) {
	for _, metaOnly := range []bool{false, true} {
		e, cls, chat := sessionEnv(t, "yes")
		if metaOnly {
			e.outbound("src_chat", registry.ScopeMeta, "")
		}
		chatMessage(t, e, "ev_parent", "Ops", "ou_alice", "Deploy failed on prod, @helper please fix the config", []string{"k:msg:1"}, e.now.Add(-time.Hour), "ignored", "")
		chatMessage(t, e, "ev_sibling", "Ops", "ou_carol", "+1", []string{"k:msg:3", "k:msg:1"}, e.now.Add(-30*time.Minute), "ignored", "")
		chatMessage(t, e, "ev_reply", "Ops", "ou_bob", "fixed", []string{"k:msg:2", "k:msg:1"}, e.now, "pending", "")
		if err := e.svc.Process(bg); err != nil {
			t.Fatal(err)
		}
		q1, q2 := screenQuestions(t, cls, "ou_bob")
		if metaOnly {
			for _, q := range []model.Question{q1, q2} {
				if strings.Contains(string(q.Input), "reply_to") || strings.Contains(q.Criteria, "reply_to") || strings.Contains(string(q.Input), "Deploy failed") {
					t.Fatalf("meta-only scope must not send the replied-to message: %s / %q", q.Input, q.Criteria)
				}
			}
			for _, r := range chat.calls {
				if strings.Contains(r.User, "Deploy failed") {
					t.Fatalf("meta-only scope must not send the replied-to message to the chat endpoint: %s", r.User)
				}
			}
			continue
		}
		var in struct {
			ReplyTo struct{ Sender, Text string } `json:"reply_to"`
		}
		if err := json.Unmarshal(q1.Input, &in); err != nil {
			t.Fatal(err)
		}
		if in.ReplyTo.Sender != "ou_alice" || in.ReplyTo.Text != "Deploy failed on prod, @helper please fix the config" {
			t.Fatalf("reply_to is the message the reply continues, not a later sibling: %s", q1.Input)
		}
		if string(q1.Input) != string(q2.Input) {
			t.Fatalf("both questions share one input: %s / %s", q1.Input, q2.Input)
		}
		if !strings.Contains(q1.Criteria, "reply_to") || strings.Contains(q2.Criteria, "reply_to") {
			t.Fatalf("only question 1 gets the reply note: %q / %q", q1.Criteria, q2.Criteria)
		}
	}
}
