//go:build e2e

package authz

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// TestDeclarationMigrateRoundTrip 走声明接管的整条路（设计 §6.17，决定 119）：新声明列出旧声明占着的 id，提交与确认都不失败、
// 这个 id 暂不登记；停用旧声明后迁移，条目的显示名、句柄、默认值与项目名单原样保留；反向再迁回，与原条目一致。
func TestDeclarationMigrateRoundTrip(t *testing.T) {
	k := newKit(t)
	const id = "acc-mig.cli"
	decl := func(harness, label, handle string) string {
		b, _ := json.Marshal(map[string]any{"harness": harness,
			"headless": map[string]any{"command": []string{"/bin/sh", "-c", "true", "{prompt}"}, "session": map[string]any{"extract": "$.session_id"},
				"access": map[string]any{"read": []string{"--access=read"}}},
			"overrides": map[string]any{"model": map[string]any{"label": map[string]string{"zh": "模型", "en": "Model"}, "args": []string{"--model", "{model}"}, "choices": []string{"m1"}, "role": "model"}},
			"executors": []map[string]any{{"id": id, "kind": "external-cli", "label": label, "handle": json.RawMessage(handle)}}})
		return string(b)
	}
	entry := func() map[string]any {
		var l struct {
			Executors []map[string]any `json:"executors"`
		}
		_ = json.Unmarshal([]byte(k.webOK("GET", "/v1/executors", "", 200)), &l)
		for _, e := range l.Executors {
			if e["id"] == id {
				for _, derived := range []string{"agent", "startable", "overridable", "disabled"} {
					delete(e, derived) // 随所属声明的现状变化，不是条目本身
				}
				return e
			}
		}
		k.t.Fatalf("%s not in the directory", id)
		return nil
	}
	migrate := func(from, to string, extra ...string) []string {
		return append([]string{"executors", "declaration", "migrate", from, "--to", to}, extra...)
	}

	k.webOK("POST", "/v1/settings/commands", decl("acc-old", "Old", `{"profile":"p1"}`), 201)
	k.webOK("PUT", "/v1/executors/"+id+"/overrides", `{"values":{"model":"m1"}}`, 200)
	k.webOK("PUT", "/v1/settings/projects/"+k.Projects["acc-work"]+"/allowed-executors", `{"executors":["`+workHost+`","`+id+`"]}`, 200)
	before := entry()

	// 确认顺序：新声明列出旧声明占着的 id，提交与确认都不失败，这个 id 暂不登记。
	k.expect("declare acc-new", k.Apa(k.DEL, decl("acc-new", "New", `{"pane":"x"}`), "declare", "-"), 0)
	if body := k.webOK("POST", "/v1/settings/declarations/acc-new/1/confirm", "", 200); !strings.Contains(body, `"held":["`+id+`"]`) {
		t.Fatalf("confirm acc-new: %s", body)
	}
	if got := entry(); got["harness"] != "acc-old" || got["label"] != "Old" {
		t.Fatalf("confirming acc-new must not touch the entry: %v", got)
	}

	if r := k.Apa(k.OBS, "", "executors", "declaration", "migrate", "--help"); r.Code != 0 || !strings.Contains(r.Stdout, "declaration migrate <from> --to <to>") {
		t.Fatalf("help: %d %s", r.Code, r.Stdout)
	}
	r := k.Apa(k.OBS, "", migrate("acc-old", "acc-new", "--dry-run")...)
	k.expect("dry-run while acc-old is active", r, 0)
	if !strings.Contains(r.Stdout, `"from_active"`) {
		t.Fatalf("dry-run: %s", r.Stdout)
	}
	k.expect("migrate with the agents group closed", k.Apa(k.DEL, "", migrate("acc-old", "acc-new")...), exitTierClosed)
	k.expect("migrate while acc-old is active", k.OwnerApa("", migrate("acc-old", "acc-new")...), 6)

	k.webOK("POST", "/v1/settings/declarations/acc-old/disable", "", 200)
	if r := k.Apa(k.OBS, "", migrate("acc-old", "acc-new", "--dry-run")...); r.Code != 0 || strings.Contains(r.Stdout, "blockers") {
		t.Fatalf("dry-run after disabling: %d %s", r.Code, r.Stdout)
	}
	k.OwnerApaOK("", migrate("acc-old", "acc-new")...)
	after := entry()
	if after["harness"] != "acc-new" {
		t.Fatalf("not migrated: %v", after)
	}
	after["harness"] = "acc-old"
	if a, b := toJSON(after), toJSON(before); a != b {
		t.Fatalf("entry changed beyond harness:\n%s\n%s", a, b)
	}
	if !strings.Contains(k.allowed("acc-work"), id) {
		t.Fatal("the project list must keep the executor")
	}
	if evs := k.audit(url.Values{"type": {"executor.migrated"}}); len(evs) != 1 || evs[0].Object != "executors:"+id || evs[0].Payload["to"] != "acc-new" {
		t.Fatalf("audit %+v", evs)
	}

	// 迁回：条件对称。
	k.webOK("POST", "/v1/settings/declarations/acc-new/disable", "", 200)
	k.webOK("POST", "/v1/settings/declarations/acc-old/enable", "", 200)
	k.webOK("POST", "/v1/settings/declarations/acc-old/1/confirm", "", 200)
	k.OwnerApaOK("", migrate("acc-new", "acc-old", "--executor", id)...)
	if a, b := toJSON(entry()), toJSON(before); a != b {
		t.Fatalf("round trip differs:\n%s\n%s", a, b)
	}
}

func toJSON(v any) string { b, _ := json.Marshal(v); return string(b) }
