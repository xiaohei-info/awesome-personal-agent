//go:build e2e

package workbench

import (
	"fmt"
	"strings"
	"testing"
)

// TestFlowBoardDragFilter 验收看板拖拽、视图记忆、带筛选跳转与子事项区（界面设计 §3.3、§9.3、§9.4，主文档决定 115）。
// HTTP 层断言页面依赖的契约（拖放就是带 If-Match 的阶段转移，等你决定与待验收进不去；父子关系两端都读得到）；
// 页面上的拖拽、记忆、筛选标签与父子跳转由 ego-browser 在真实浏览器里走一遍（本机没有时跳过并说明）。数据只建几件。
func TestFlowBoardDragFilter(t *testing.T) {
	k := newKit(t)
	work, home := k.Projects["acc-work"], k.Projects["acc-home"]
	var drag, parent, kidA, kidB, propWork, propHome string

	k.step("ACT-BRD-01 准备：一件进行中、父事项带两个子事项、两个项目各一条建议", func(t *testing.T) {
		drag = k.webItem(map[string]any{"kind": "task", "title": "BRD-拖我", "project": work})
		parent = k.webItem(map[string]any{"kind": "task", "title": "BRD-父", "project": work})
		kidA = k.webItem(map[string]any{"kind": "task", "title": "BRD-子甲", "project": work})
		kidB = k.webItem(map[string]any{"kind": "task", "title": "BRD-子乙", "project": work})
		for _, c := range []string{kidA, kidB} {
			k.webOK("POST", "/items/"+c+"/relations", fmt.Sprintf(`{"to":%q,"type":"parent"}`, parent), 200)
		}
		k.webDone(kidA)
		propWork = idOfOut(t, k.apa(k.WRK, 0, "item", "add", "--kind", "task", "--title", "BRD-建议-工作", "--project", work).Stdout)
		propHome = idOfOut(t, k.apa(k.WRK, 0, "item", "add", "--kind", "task", "--title", "BRD-建议-家里", "--project", home).Stdout)
		eq(t, "建议阶段", k.phase(propWork), "proposed")
	})

	k.step("ACT-BRD-02 拖放的契约：带 If-Match 的阶段转移；版本过时被拒；等你决定进不去", func(t *testing.T) {
		v := k.version(drag)
		if r := k.WebWith("POST", "/v1/items/"+drag+"/transition", `{"to":"waiting","reason":"在事项列表的看板上移动","waiting_on":{"kind":"human","ref":"老王"}}`, map[string]string{"If-Match": fmt.Sprint(v - 1)}); r.Code != 409 {
			t.Fatalf("过时版本应 409，得到 %d %s", r.Code, r.Body)
		}
		if r := k.WebWith("POST", "/v1/items/"+drag+"/transition", `{"to":"waiting","reason":"在事项列表的看板上移动","waiting_on":{"kind":"human","ref":"老王"}}`, map[string]string{"If-Match": fmt.Sprint(v)}); r.Code != 200 {
			t.Fatalf("拖到等待: HTTP %d %s", r.Code, r.Body)
		}
		eq(t, "拖后阶段", k.phase(drag), "waiting")
		// 进等你决定要先有问题（内核拒）；待验收由执行者交回，看板上拖不进去是页面的列规则（ACT-BRD-04 与前端测试）。
		if r := k.Web("POST", "/v1/items/"+drag+"/transition", `{"to":"needs_input","reason":"在事项列表的看板上移动"}`); r.Code == 200 {
			t.Error("拖进等你决定不应成功")
		}
		eq(t, "被拒后阶段不变", k.phase(drag), "waiting")
		k.webOK("POST", "/items/"+drag+"/transition", `{"to":"open","reason":"在事项列表的看板上撤销"}`, 200)
	})

	k.step("ACT-BRD-03 父子：父事项读得到两个子事项，子事项读得到父事项；列表带阶段与更新时间", func(t *testing.T) {
		var p struct {
			Relations []struct{ Type, From, To string } `json:"relations"`
		}
		jsonOf(t, k.webOK("GET", "/items/"+parent, "", 200), &p)
		kids := map[string]bool{}
		for _, r := range p.Relations {
			if r.Type == "parent" && r.To == parent {
				kids[r.From] = true
			}
		}
		if !kids[kidA] || !kids[kidB] || len(kids) != 2 {
			t.Fatalf("父事项的子事项 = %v", kids)
		}
		var c struct {
			Relations []struct{ Type, From, To string } `json:"relations"`
		}
		jsonOf(t, k.webOK("GET", "/items/"+kidB, "", 200), &c)
		up := ""
		for _, r := range c.Relations {
			if r.Type == "parent" && r.From == kidB {
				up = r.To
			}
		}
		eq(t, "子事项的父事项", up, parent)
		var l struct {
			Items []map[string]any `json:"items"`
		}
		jsonOf(t, k.webOK("GET", "/items", "", 200), &l)
		for _, it := range l.Items {
			if it["id"] == kidA && (it["phase"] != "done" || it["updated_at"] == nil) {
				t.Errorf("列表里的子事项甲 = %v", it)
			}
		}
	})

	k.step("ACT-BRD-04 页面：拖拽改阶段与被拒提示、视图记忆、建议页按项目筛、子事项进度与父子跳转", func(t *testing.T) {
		needBrowser(t)
		defer k.closeBrowser("brd-drag-filter")
		r := k.browse("brd-drag-filter", fmt.Sprintf(`
await login();
await page.cdp("Emulation.setDeviceMetricsOverride", { width: 1440, height: 900, deviceScaleFactor: 1, mobile: false });
await page.evaluate(() => localStorage.removeItem("apa.layout.project"));
const center = (sel) => page.evaluate((s) => { const r = document.querySelector(s).getBoundingClientRect(); return { x: r.left + r.width / 2, y: r.top + Math.min(r.height / 2, 20) }; }, sel);
// ① 项目页切到看板，刷新与重新进来仍是看板（不带参数）
await page.goto(base + "/projects/" + %[1]q);
await page.waitForSelector("loc=role:button[name='看板']", { state: "visible" });
await page.click("loc=role:button[name='看板']");
await page.waitForSelector(".board", { state: "visible" });
await page.goto(base + "/projects/" + %[1]q);
await page.waitForSelector(".board", { state: "visible", timeout: 8000 });
out.remembered = await page.evaluate(() => !!document.querySelector(".board"));
out.noMoveTo = await page.evaluate(() => !document.body.textContent.includes("移到…"));
// ② 拖到已完成：鼠标按住拖过去
const card = "li.board-card[data-item='" + %[2]q + "']";
const from = await center(card);
const done = await center(".board-col[data-phase='done']");
await page.mouse.move(from.x, from.y);
await page.mouse.down();
await page.mouse.move(from.x + 10, from.y + 5, { steps: 3 });
await page.mouse.move(done.x, done.y, { steps: 12 });
out.overOk = await page.evaluate(() => document.querySelector(".board-col[data-phase='done']").getAttribute("data-over"));
await page.mouse.up();
await page.waitForFunction((id) => !!document.querySelector(".board-col[data-phase='done'] li[data-item='" + id + "']"), %[2]q, { timeout: 8000 });
out.dropped = true;
// ③ 拖进等你决定：列上写原因、松手不改
const kid = "li.board-card[data-item='" + %[3]q + "']";
const k0 = await center(kid);
const ask = await center(".board-col[data-phase='needs_input']");
await page.mouse.move(k0.x, k0.y);
await page.mouse.down();
await page.mouse.move(k0.x + 10, k0.y + 5, { steps: 3 });
await page.mouse.move(ask.x, ask.y, { steps: 12 });
out.overNo = await page.evaluate(() => document.querySelector(".board-col[data-phase='needs_input']").getAttribute("data-over"));
out.noNote = await page.evaluate(() => document.querySelector(".board-col[data-phase='needs_input'] .board-no")?.textContent ?? "");
await page.mouse.up();
// ④ 去看建议：按项目筛好，只有这个项目的建议，顶部有筛选标签
await page.click("loc=role:link[name='去看建议']");
await page.waitForURL(/\/proposals\?project=/);
await page.waitForFunction(() => document.body.textContent.includes("BRD-建议-工作"));
out.proposals = await page.evaluate(() => ({ work: document.body.textContent.includes("BRD-建议-工作"), home: document.body.textContent.includes("BRD-建议-家里"), tag: document.querySelector(".active-filters")?.textContent ?? "" }));
// ⑤ 子事项区：进度 1/2，点子乙进去，顶上链回父事项
await page.goto(base + "/items/" + %[4]q);
await page.waitForSelector("section.sub-items", { state: "visible" });
out.progress = await page.evaluate(() => document.querySelector("section.sub-items h2 .count-n").textContent);
await page.click("loc=role:link[name*='BRD-子乙']");
await page.waitForFunction((id) => location.pathname.endsWith(id), %[3]q);
await page.waitForSelector(".parent-link a", { state: "visible" });
out.parentHref = await page.evaluate(() => document.querySelector(".parent-link a").getAttribute("href"));
// ⑥ 390 宽：看板与详情都没有整页横向溢出
await page.cdp("Emulation.setDeviceMetricsOverride", { width: 390, height: 844, deviceScaleFactor: 2, mobile: true });
await page.goto(base + "/projects/" + %[1]q);
await page.waitForSelector(".board.narrow", { state: "visible" });
out.overflow390 = await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth);
await page.cdp("Emulation.clearDeviceMetricsOverride", {});
`, work, drag, kidB, parent))
		eq(t, "项目页记住看板", r["remembered"], true)
		eq(t, "卡上没有「移到…」", r["noMoveTo"], true)
		eq(t, "拖到已完成时目标列", r["overOk"], "ok")
		eq(t, "拖进等你决定时目标列", r["overNo"], "no")
		if !strings.Contains(fmt.Sprint(r["noNote"]), "需要先有问题") {
			t.Errorf("不能放的列没写原因: %v", r["noNote"])
		}
		eq(t, "拖后阶段", k.phase(drag), "done")
		eq(t, "被拒的子事项阶段不变", k.phase(kidB), "open")
		p := r["proposals"].(map[string]any)
		eq(t, "建议页有本项目的", p["work"], true)
		eq(t, "建议页没有别的项目的", p["home"], false)
		if !strings.Contains(fmt.Sprint(p["tag"]), "项目：") {
			t.Errorf("建议页没有筛选标签: %v", p["tag"])
		}
		eq(t, "子事项进度", r["progress"], "1/2")
		eq(t, "父事项链接", r["parentHref"], "/items/"+parent)
		if n, _ := r["overflow390"].(float64); n > 0 {
			t.Errorf("390 宽整页横向溢出 %vpx", n)
		}
		_ = propHome
	})
}
