//go:build e2e

package workbench

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestFlowDetailDedup 验收事项详情的讨论区与完整经过分工、子事项页显示自己的回执（界面设计 §9.4，主文档 §6.3、§7.5、§15.1）。
// HTTP 层断言页面依赖的契约：子事项自己的交回行带回执全文、父事项经过里不带；子事项交回与父事项那条发言同一时刻（讨论据此去重）；
// Agent 读子事项讨论同样读得到全文。页面上的去重、经过里一行加链接与跳转由 ego-browser 走一遍（本机没有时跳过）。数据只建两件。
func TestFlowDetailDedup(t *testing.T) {
	k := newKit(t)
	work := k.Projects["acc-work"]
	summary := "DDP 已做完\n\n- 第二段：验证通过"
	var parent, child string

	type entry struct {
		At   time.Time      `json:"at"`
		Kind string         `json:"kind"`
		Args map[string]any `json:"args"`
		Item *struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	reported := func(t *testing.T, path string) []entry {
		var tr struct {
			Entries []entry `json:"entries"`
		}
		jsonOf(t, k.webOK("GET", path, "", 200), &tr)
		var out []entry
		for _, e := range tr.Entries {
			if e.Kind == "reported" {
				out = append(out, e)
			}
		}
		return out
	}

	k.step("ACT-DDP-01 契约：子事项交回带全文、父事项经过不带；父事项同一时刻有那条发言；Agent 读子事项讨论有全文", func(t *testing.T) {
		parent = k.webItem(map[string]any{"kind": "task", "title": "DDP-父", "project": work})
		child = idOfOut(t, k.apa(k.DEL, 0, "delegate", "--parent", parent, "--assignee", "work-host.cli", "--title", "DDP-子", "--reason", "委派").Stdout)
		k.apa(k.WRK, 0, "report", child, "--outcome", "done", "--summary", summary)

		own := reported(t, "/items/"+child+"/trace")
		if len(own) != 1 || own[0].Item != nil || own[0].Args["text"] != summary || own[0].Args["outcome"] != "done" {
			t.Fatalf("子事项自己的交回行 = %+v", own)
		}
		up := reported(t, "/items/"+parent+"/trace")
		if len(up) != 1 || up[0].Item == nil || up[0].Item.ID != child || up[0].Args["text"] != nil {
			t.Fatalf("父事项经过里子事项的交回行 = %+v", up)
		}
		same := false
		for _, p := range k.progress(parent) {
			at, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(p["at"]))
			if at.Equal(up[0].At) && strings.Contains(fmt.Sprint(p["text"]), "DDP 已做完") {
				same = true
			}
		}
		eq(t, "父事项在交回那一刻有回执发言", same, true)

		var th struct {
			Entries []entry `json:"entries"`
		}
		jsonOf(t, k.apa(k.WRK, 0, "item", "thread", child).Stdout, &th)
		found := false
		for _, e := range th.Entries {
			found = found || (e.Kind == "reported" && e.Args["text"] == summary)
		}
		eq(t, "Agent 读子事项讨论有回执全文", found, true)
	})

	k.step("ACT-DDP-02 页面：讨论不重复子事项的派出与交回；经过里发言一行可跳；子事项页有自己的回执", func(t *testing.T) {
		needBrowser(t)
		defer k.closeBrowser("ddp-detail")
		r := k.browse("ddp-detail", fmt.Sprintf(`
await login();
await page.cdp("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
await page.goto(base + "/items/" + %[1]q);
await page.waitForSelector("section.discussion li.comment", { state: "visible" });
out.childRows = await page.evaluate(() => document.querySelectorAll("section.discussion .stream li.stream-event[data-kind]").length);
out.comments = await page.evaluate(() => document.querySelectorAll("section.discussion li.comment").length);
// "Full history" mounts its trail only when opened (it shows the trail read for the discussion).
await page.evaluate(() => { for (const d of document.querySelectorAll("details[aria-label='变更']")) d.open = true; });
await page.waitForSelector("ol.trace li[data-kind='progress'] .said-line a", { state: "visible" });
out.delegatedLine = await page.evaluate(() => document.querySelector("ol.trace li[data-kind='delegated']")?.textContent ?? "");
out.waitingRows = await page.evaluate(() => [...document.querySelectorAll("ol.trace li[data-kind='phase']")].filter((li) => li.textContent.includes("等待中")).length);
out.oneLine = await page.evaluate(() => { const el = document.querySelector("ol.trace li[data-kind='progress'] .line-1"); return el.getBoundingClientRect().height < 30; });
await page.click("ol.trace li[data-kind='progress'] .said-line a");
await page.waitForFunction(() => location.hash.startsWith("#c-"));
await page.waitForTimeout(500);
out.landed = await page.evaluate(() => { const el = document.getElementById(decodeURIComponent(location.hash.slice(1))); if (!el) return false; const r = el.getBoundingClientRect(); return el.matches("li.comment") && r.top >= 0 && r.top < window.innerHeight; });
await page.goto(base + "/items/" + %[2]q);
await page.waitForSelector("section.discussion li.stream-event[data-kind='reported'] .report-text", { state: "visible" });
out.childReport = await page.evaluate(() => document.querySelector("section.discussion li.stream-event[data-kind='reported'] .report-text").textContent);
`, parent, child))
		eq(t, "父事项讨论里子事项的行", r["childRows"], float64(0))
		if n, _ := r["comments"].(float64); n < 1 {
			t.Errorf("父事项讨论没有回执发言: %v", r["comments"])
		}
		if !strings.Contains(fmt.Sprint(r["delegatedLine"]), "本事项改成") {
			t.Errorf("「等待中」没有并进派出行: %v", r["delegatedLine"])
		}
		eq(t, "经过里单独的「等待中」行", r["waitingRows"], float64(0))
		eq(t, "经过里的发言只占一行", r["oneLine"], true)
		eq(t, "点链接落到讨论里那条", r["landed"], true)
		if !strings.Contains(fmt.Sprint(r["childReport"]), "第二段：验证通过") {
			t.Errorf("子事项页没有回执全文: %v", r["childReport"])
		}
	})
}
