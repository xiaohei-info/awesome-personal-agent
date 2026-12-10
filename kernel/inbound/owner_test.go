package inbound

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/outcall/model"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/sources/runner"
)

// Who the owner is (§9.3) reaches both judge questions, the source batch and the daily review, including prompts the
// owner has replaced; with neither the setting nor declared identifiers, nothing is added.
func TestOwnerIdentityInJudgeBatchAndDailyPrompts(t *testing.T) {
	for _, tc := range []struct {
		name, identity string
		ids            []string
	}{
		{"setting and source identifiers", "昵称阿江", []string{"ou_me", "本人称呼"}},
		{"source identifiers only", "", []string{"ou_me"}},
		{"nothing configured", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cls := &spyClassifier{fn: func(qs []model.Question) model.JudgeResult {
				ans := make([]model.Answer, len(qs))
				for i, q := range qs {
					ans[i] = model.Answer{ID: q.ID, PYes: 0.90, Source: "classifier"}
				}
				return model.JudgeResult{Answers: ans, Healthy: true}
			}}
			e := setupUnifiedJudgeEnv(t, cls, "", "")
			e.svc.o.OwnerIDs = func(domain.Source) []string { return tc.ids }
			_, runsDir := registerBatchAgent(t, e, policy.SourcePipeline{
				OwnerIdentity: tc.identity, BatchPrompt: "MY BATCH PROMPT", UrgentImmediate: true,
			})
			check := func(what, text string) {
				t.Helper()
				for _, want := range append([]string{tc.identity}, tc.ids...) {
					if !strings.Contains(text, want) {
						t.Fatalf("%s lacks %q:\n%s", what, want, text)
					}
				}
				if tc.identity == "" && tc.ids == nil && (strings.Contains(text, "本人是谁") || strings.Contains(text, "本人身份（用来")) {
					t.Fatalf("%s must not carry an empty identity section:\n%s", what, text)
				}
			}

			ingestOne(t, e, "src_mail", "mail", "ev_1", "mail.received", "hello")
			if err := e.svc.Process(bg); err != nil {
				t.Fatal(err)
			}
			for _, q := range cls.batches[0] {
				check("judge criteria", q.Criteria)
			}
			if err := e.svc.TickQueue(bg); err != nil {
				t.Fatal(err)
			}
			batch, err := os.ReadFile(filepath.Join(runsDir, latestBatchRun(t, e).Run.ID, "prompt.txt"))
			if err != nil {
				t.Fatal(err)
			}
			check("batch prompt", string(batch))

			setDailyReview(t, e, policy.DailyReview{At: "05:00"})
			enqueueEvent(t, e, "win_1", runner.LevelDaily, "secret", e.now.Add(-48*time.Hour))
			if _, err := e.svc.RunDailyNow(bg); err != nil {
				t.Fatal(err)
			}
			daily, err := os.ReadFile(filepath.Join(runsDir, dailyRuns(t, e)[0].Run.ID, "prompt.txt"))
			if err != nil {
				t.Fatal(err)
			}
			check("daily prompt", string(daily))
		})
	}
}
