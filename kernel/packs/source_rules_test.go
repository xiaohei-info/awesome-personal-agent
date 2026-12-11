package packs

import (
	"strings"
	"testing"
)

func rulePack(rule string) string {
	return v2Head + "source_rules:\n  - id: r\n    match: {source_type: s}\n" + rule
}

// ACT-IRL-06/13/14/15、ACT-DGA-03（附录 C.11）：来源规则的出口、where[] 与 project_by 校验。
func TestSourceRuleExitsAndWhereValidation(t *testing.T) {
	ok := []string{
		"    then: proposed\n", "    then: ignore\n", "    then: process\n",
		"    then: digest\n", "    project_by: draft\n    then: process\n", "    project_by: none\n",
		"    where: [{field: sender, op: eq, value: alice}]\n",
		"    where: [{field: sender, op: in, value: [bob, carol]}]\n",
		"    where: [{field: metrics.size, op: gte, value: 10}, {field: metrics.size, op: lt, value: 20}]\n",
		"    where: [{field: metrics.level, op: changed}]\n",
		"    where: [{field: subject, op: contains, value: x}, {field: sender, op: prefix, value: y}]\n",
		"    then: alert\n    mode: observe\n    where: [{field: metrics.value, op: crosses_above, value: 90}]\n",
	}
	for _, r := range ok {
		if got := validate(t, rulePack(r), nil); got != "" {
			t.Errorf("%q rejected: %s", r, got)
		}
	}
	bad := []struct{ rule, want string }{
		{"    then: archive\n", "then"},
		{"    then: screen\n", "then"},
		{"    then: judge\n", "then"},
		{"    then: extract\n", "then"},
		{"    then: alert\n", "alert rule must carry where[]"},
		{"    where: [{field: sender, op: regex, value: a}]\n", "op"},
		{"    where: [{field: metrics.size, op: contains, value: x}]\n", "compares text"},
		{"    where: [{field: sender_verified, op: prefix, value: x}]\n", "compares text"},
		{"    where: [{field: subject, op: contains, value: 5}]\n", "non-empty string"},
		{"    where: [{field: subject, op: prefix, value: \"\"}]\n", "non-empty string"},
		{"    where: [{field: subject, op: changed}]\n", "changed can only be used on metrics.<name>"},
		{"    where: [{field: sender, op: crosses_below, value: 5}]\n", "metrics.<name>"},
		{"    where: [{field: metrics.v, op: changed, value: 1}]\n", "takes no value"},
		{"    where: [{field: metrics.v, op: crosses_above}]\n", "needs a numeric value"},
		{"    where: [{field: subject, op: gt, value: 1}]\n", "metrics.<name>"},
		{"    where: [{field: metrics.v, op: gt, value: big}]\n", "metrics.<name>"},
		{"    where: [{field: sender, op: in, value: bob}]\n", "list"},
		{"    where: [{field: colour, op: eq, value: red}]\n", "standard event field"},
		{"    project_by: nowhere\n", "project_by"},
	}
	for _, c := range bad {
		got := validate(t, rulePack(c.rule), nil)
		if got == "" || !strings.Contains(got, c.want) {
			t.Errorf("%q: error %q, want it to contain %q", c.rule, got, c.want)
		}
	}
}

// urgent: true only rides on a pass-through rule (then: proposed, or then omitted); with any other exit there is no
// pass-through to make urgent and the pack is refused (Appendix C.5).
func TestSourceRuleUrgentOnlyWithProposed(t *testing.T) {
	for _, r := range []string{"    then: proposed\n    urgent: true\n", "    urgent: true\n", "    then: process\n    urgent: false\n"} {
		if got := validate(t, rulePack(r), nil); got != "" {
			t.Errorf("%q rejected: %s", r, got)
		}
	}
	for _, then := range []string{"process", "ignore", "digest", "alert\n    where: [{field: metrics.v, op: gt, value: 1}]"} {
		r := "    then: " + then + "\n    urgent: true\n"
		if got := validate(t, rulePack(r), nil); !strings.Contains(got, "urgent is only for pass-through rules") {
			t.Errorf("%q: error %q, want urgent refused", r, got)
		}
	}
}

// FIX-4：旧流程的规则级字段（screen、prescreen、draft、extract、notify_urgent）一律在加载时明确拒绝。
func TestLegacySourceRuleFieldsRejected(t *testing.T) {
	cases := []struct{ field, line string }{
		{"screen", "    screen: acc-screen\n"},
		{"prescreen", "    prescreen: none\n"},
		{"draft", "    draft: custom-draft\n"},
		{"extract", "    extract: custom-extract\n"},
		{"notify_urgent", "    notify_urgent: true\n"},
	}
	for _, tc := range cases {
		got := validate(t, rulePack("    then: process\n"+tc.line), nil)
		if got == "" || !strings.Contains(got, tc.field) {
			t.Errorf("field %s: error %q, want rejection mentioning field name", tc.field, got)
		}
	}
}

// then: start_flow (C.5, W29) carries its parameters under flow; exactly one of playbook and coordinator, an existing
// until_template, budget keys within the caps, autonomy only tightened. flow is refused on any other exit.
func TestSourceRuleStartFlow(t *testing.T) {
	until := map[string]string{"until": "---\nagent: task\n---\nreplied in the thread\n"}
	ok := "    then: start_flow\n    flow: {coordinator: main, until_template: until, budget: {max_turns: 5}, autonomy: {merge_own: owner}}\n"
	if got := validate(t, rulePack(ok), until); got != "" {
		t.Fatalf("start_flow rejected: %s", got)
	}
	bad := []struct{ rule, want string }{
		{"    then: start_flow\n", "needs its parameters under flow"},
		{"    then: proposed\n    flow: {coordinator: main, until_template: until}\n", "only for then: start_flow"},
		{"    then: start_flow\n    flow: {until_template: until}\n", "exactly one of playbook and coordinator"},
		{"    then: start_flow\n    flow: {coordinator: main, playbook: p, until_template: until}\n", "exactly one of playbook and coordinator"},
		{"    then: start_flow\n    flow: {coordinator: main, until_template: nope}\n", "until_template"},
		{"    then: start_flow\n    flow: {coordinator: main, until_template: until, autonomy: {merge_own: auto}}\n", "tightened to owner"},
		{"    then: start_flow\n    flow: {coordinator: main, until_template: until, budget: {max_turns: 1000}}\n", "out of range"},
		{"    then: start_flow\n    mode: auto\n    flow: {coordinator: main, until_template: until}\n", "mode auto"},
	}
	for _, c := range bad {
		if got := validate(t, rulePack(c.rule), until); got == "" || !strings.Contains(got, c.want) {
			t.Errorf("%q: error %q, want it to contain %q", c.rule, got, c.want)
		}
	}
}
