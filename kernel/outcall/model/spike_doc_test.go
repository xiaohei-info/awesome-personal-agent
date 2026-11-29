package model

import (
	"os"
	"strings"
	"testing"
)

// ACT-GATE-05、ACT-GATE-06：SPIKE-CLS-BATCH、SPIKE-LOGPROB 的替身部分结论写回 §8.8、§21.3、附录 D.7，
// 默认值不得写成已在真实端点确认；设置页的协议选项不含 chat-logprobs。
func TestSpikeSubstituteConclusionsWrittenBack(t *testing.T) {
	read := func(p string) string {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	design := read("../../../docs/solution-design.md")
	i := strings.Index(design, "**Stand-in conclusions from development acceptance**")
	if i < 0 {
		t.Fatal("§8.8 lacks substitute conclusions")
	}
	sec := design[i:]
	sec = sec[:strings.Index(sec, "**Not a classification endpoint**")]
	for _, w := range []string{"ACT-JDP-06", "ACT-JDP-07", "ACT-JDP-08", "TestChatLogprobsConversion", "have not yet been confirmed on real endpoints", "L8"} {
		if !strings.Contains(sec, w) {
			t.Errorf("§8.8 conclusions miss %q", w)
		}
	}
	for _, id := range []string{"SPIKE-LOGPROB", "SPIKE-CLS-BATCH"} {
		var row string
		for _, l := range strings.Split(design, "\n") {
			if strings.HasPrefix(l, "| `"+id+"`") {
				row = l
			}
		}
		if !strings.Contains(row, "test-double part verified, see §8.8") {
			t.Errorf("§21.3 row %s not updated", id)
		}
	}
	appx := read("../../../docs/appendix-d-adapters.md")
	if strings.Count(appx, "test double (main document §8.8)") != 2 {
		t.Error("appendix D.7 not updated")
	}
	web := read("../../../web/src/features/settings-models/SettingsModelsPage.tsx")
	// 选项是 system-one 与 probability-judgment/1；chat-logprobs 在 SPIKE-LOGPROB 有结论前不出现在选项里。
	if !strings.Contains(web, `const JUDGE_PROTOCOLS = [SYSTEM_ONE, PJ];`) || strings.Contains(web, `"chat-logprobs"`) {
		t.Error("settings page must offer system-one and probability-judgment/1 only")
	}
}
