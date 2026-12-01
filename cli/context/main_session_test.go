package context_test

import (
	"encoding/json"
	"strings"
	"testing"

	_ "github.com/xiaohei-info/awesome-personal-agent/cli/pending"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/auth"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/executors"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/policy"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 主 Agent 的钥匙不带 APA_SESSION 时按设置里的主会话 ID 归属，别的 Agent 照旧报错；显式会话优先；harness 以钥匙为准。
func TestMainSessionFallbackAndKeyHarness(t *testing.T) {
	k := newKernel(t)
	if err := executors.Register(k.x, executors.Options{Owner: "me"}); err != nil {
		t.Fatal(err)
	}
	k.owner("executor.register", executors.Declaration{Harness: "mine", Headless: &executors.Headless{
		Command: []string{"mine", "{prompt}", "{run_dir}"}, Session: executors.Session{Extract: "$.session_id"},
		Resume: []string{"--resume", "{session_id}"}, Access: map[string][]string{"read": {}}}})
	key := func(harness string) (secret string) {
		if err := k.st.Update(bg, func(tx *store.Tx) (err error) {
			_, secret, err = k.au.Issue(tx, auth.Spec{Kind: auth.Delegate, Harness: harness, Audience: auth.AudienceInternal})
			return
		}); err != nil {
			t.Fatal(err)
		}
		return
	}
	mine, other := key("mine"), key("other")
	setting := func(session string) {
		if err := k.st.Update(bg, func(tx *store.Tx) error {
			_, err := policy.Update(tx, domain.Actor{Type: domain.ActorHuman, Principal: "owner", Via: domain.ViaWeb}, "test", func(p *policy.Policy) error {
				p.MainExecutor, p.MainSessionID = "mine", session
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	var p domain.Project
	if err := json.Unmarshal([]byte(k.must("project", "create", "--name", "p").out), &p); err != nil {
		t.Fatal(err)
	}
	told := func(token string, vars map[string]string) result {
		return k.apaTok(token, vars, "pending", "told", "nope:1")
	}
	needsSession := func(r result) bool { return strings.Contains(r.errOut, "a session is required") }

	setting("")
	if r := told(mine, nil); !needsSession(r) {
		t.Fatalf("without the setting the main agent still needs a session: %+v", r)
	}
	setting("main-thread")
	if r := told(mine, nil); needsSession(r) || !strings.Contains(r.errOut, "no pending entry") {
		t.Fatalf("main agent must fall back to the setting: %+v", r)
	}
	if r := k.apaTok(mine, nil, "pending", "list"); r.code != 0 {
		t.Fatalf("pending list: %+v", r)
	}
	if r := told(other, nil); !needsSession(r) {
		t.Fatalf("another agent must not borrow the main session: %+v", r)
	}

	actor := func(vars map[string]string) (a domain.Actor) {
		r := k.apaTok(mine, vars, "item", "add", "--kind", "task", "--title", "t", "--reason", "r")
		var out struct{ ID string }
		if r.code != 0 || json.Unmarshal([]byte(r.out), &out) != nil {
			t.Fatalf("add: %+v", r)
		}
		if err := k.st.View(bg, func(tx *store.Tx) error {
			es, err := eventlog.Read(tx, 0, 1000)
			for _, e := range es {
				if e.Event.Object == out.ID {
					a = e.Event.Actor
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := actor(nil); a.Session != "main-thread" || a.Harness != "mine" {
		t.Fatalf("fallback actor: %+v", a)
	}
	if a := actor(map[string]string{"APA_SESSION": "chat", "APA_HARNESS": "lie"}); a.Session != "chat" || a.Harness != "mine" {
		t.Fatalf("explicit session wins, key harness wins: %+v", a)
	}
}
