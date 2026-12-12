//go:build e2e

package hostplugin

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestFlowWakeLease 对应验收文档 flow-wake-lease（替身版，ACT-WAK-01..09）：
// 真实 apa 二进制 + STUB_HARNESS（未声明唤醒时拉起的无头运行）+ HTTP 调用扮演网关插件（持 DELO）+ 机器人替身 + 测试时钟。
// 2026-12-02 改写：运行不再换取凭据；唤醒回合用所属 Agent（acc-stub-wake）自己的钥匙写账本，租约在网关插件领取投递时记。
// 真实网关里注入回合、插件工具可调用的部分由本机升级验证 L9 承接。
func TestFlowWakeLease(t *testing.T) {
	f := newWakeKernel(t)
	bot := f.StartChannelExt() // 决策路由到渠道 acc-chan，机器人替身记录向"本人"发出的消息
	for _, r := range []string{headlessR, wakeR, shortR} {
		f.autoRule(r)
	}
	f.webOK("PUT", "/settings/policy", `{"disturb":{"routes":{"decision":"acc-chan","reminder":"web","brief":"web","health":"web"},"merge_window_sec":2}}`, 200)

	// 唤醒的网关钥匙是未归属 Agent 的 delegate（DELO，唤醒路由按钥匙的 Agent 归属分）；各步要用的普通决策事先备好。
	// 2026-11-24 起租约只记录、不降级：唤醒期间 DELO 始终按自己的级别与档位判定（未归属 Agent，二档为 23）。
	var dec [5]string
	for i := range dec {
		dec[i] = f.decision("acc-open", fmt.Sprintf("WAK-D%d", i+1))
	}

	var i1, child, run1 string // WAK-I1 与它的唤醒运行
	var key string             // acc-stub-wake 这个 Agent 的常驻钥匙：唤醒回合里的写入用它

	f.step("ACT-WAK-01 显式声明唤醒并建主会话角色规则", func(t *testing.T) {
		// 未声明 main_session.launch：命中 runner=main_session 规则的 Run 记 launch=headless。
		h := f.tagged("wak01-headless", "acc-wake-headless")
		r := f.waitRun(h)
		if r.Launch != "headless" || r.Runner != "main_session" {
			t.Fatalf("未声明唤醒时 Run 应为 runner=main_session、launch=headless: %+v", r)
		}

		// WRK 提交 acc-stub-wake 的声明（main_session.launch: wake，其余同 acc-stub），确认前不走唤醒。
		bin := f.Bin["stub-harness"]
		decl, _ := json.Marshal(map[string]any{"harness": wakeHN,
			"headless": map[string]any{"command": []string{bin, "{prompt}"}, "session": map[string]any{"extract": "$.session_id"},
				"resume": []string{bin, "--resume", "{prompt}"},
				"access": map[string]any{"read": []string{"--access=read"}, "edit": []string{"--access=edit"}, "full": []string{"--access=full"}}},
			"main_session": map[string]any{"launch": "wake"}})
		d := f.Apa(f.WRK, string(decl), "declare", "-")
		var out struct {
			Rev int `json:"rev"`
		}
		if d.Code != 0 || json.Unmarshal([]byte(d.Stdout), &out) != nil || out.Rev < 1 {
			t.Fatalf("apa declare: %d %s%s", d.Code, d.Stdout, d.Stderr)
		}
		pre := f.tagged("wak01-unconfirmed", "acc-wake")
		time.Sleep(3 * time.Second)
		for _, r := range f.runs(pre) {
			if r.Launch == "wake" {
				t.Fatalf("声明未确认就走了唤醒: %+v", r)
			}
		}
		f.webOK("POST", "/settings/declarations/"+wakeHN+"/"+itoa(out.Rev)+"/confirm", "", 200)
		key = f.AgentKey(wakeHN)

		if pending := f.webOK("GET", "/settings/declarations", "", 200); strings.Contains(pending, wakeHN) {
			t.Errorf("确认后 %s 不应还在待确认清单里: %s", wakeHN, pending)
		}
		if active := f.webOK("GET", "/settings/commands", "", 200); !strings.Contains(active, wakeHN) || !strings.Contains(active, `"wake"`) {
			t.Errorf("Web 设置页应显示 %s 的唤醒声明已确认: %s", wakeHN, active)
		}
		if rules := f.webOK("GET", "/rules", "", 200); !strings.Contains(rules, `"auto"`) {
			t.Errorf("Web 规则页应显示规则为 auto: %s", rules)
		}
	})

	f.step("ACT-WAK-02 产出唤醒投递，内核不外呼", func(t *testing.T) {
		i1 = f.tagged("WAK-I1", "acc-wake")
		r := f.waitRun(i1)
		run1 = r.ID
		if r.Launch != "wake" || r.State != "running" || r.Runner != "main_session" {
			t.Fatalf("Run 应为 launch=wake、状态 running: %+v", r)
		}
		if _, err := os.Stat(filepath.Join(f.Home, "runs", run1, "stub-harness-env.json")); err == nil {
			t.Error("STUB_HARNESS 不应被拉起，却留下了运行环境记录")
		}
		// 备一个带 PR 的委派子事项，挂上白名单内外各一条跟进消息（ACT-WAK-05 用）。
		child = f.attachedChild(f.add("acc-open", "WAK-PARENT", "open"))
		d := f.gatewayClaim(f.DELO, 5)
		if d == nil || d.Class != "wake" || d.Run != run1 || d.Item != i1 {
			t.Fatalf("应领到 class=wake、带运行 id 的投递: %+v", d)
		}
		lacks(t, "唤醒投递", d.Raw, "apa_run_", "token", "credential")
		if r := f.APIRaw("POST", "/v1/deliveries/"+d.ID+"/ack", `{"version":`+strconv.FormatFloat(d.Version, 'f', -1, 64)+`,"external_ref":"`+run1+`"}`, f.DELO); r.Code != 200 {
			t.Errorf("网关插件领取后回报送达: HTTP %d %s", r.Code, r.Body)
		}
		time.Sleep(3 * time.Second)
		for _, m := range bot.Sent() { // 前面步骤里失败的运行已按打扰策略通知过本人；唤醒本身不能向本人发消息
			if strings.Contains(m.Text, "WAK-I1") || strings.Contains(m.Text, i1) || strings.Contains(m.Text, run1) {
				t.Errorf("唤醒运行不应向本人发消息: %+v", m)
			}
		}
	})

	f.step("ACT-WAK-03 网关插件领取投递时记租约，没有换凭据这一步", func(t *testing.T) {
		ev := f.waitEvent("唤醒租约开启的记录", ofRun("wake.lease_opened", run1))
		if c, _ := ev.Payload["credential"].(string); c == "" || c != f.credentialOf(f.DELO) {
			t.Errorf("租约应记在领取所用的 delegate 钥匙上: %s", ev.Raw)
		}
		if r := f.APIRaw("POST", "/v1/runs/"+run1+"/credential", "", f.DELO); r.Code != 404 {
			t.Errorf("换取运行凭据的路由应不存在: HTTP %d %s", r.Code, r.Body)
		}
		pytest(t, "plugins/hermes/tests/wake/test_wake.py",
			"test_wake_delivery_opens_turn_with_run_id_and_no_credential", "test_no_tool_of_its_own_is_registered", "test_notice_is_injected_as_facts_without_credential")
	})

	d1, d2 := dec[0], dec[1]
	// 2026-11-24 改写（本人决定取消租约降级）：唤醒期间 delegate 钥匙按钥匙本身判定——能改任意事项，
	// 二档仍按它的档位（未归属 Agent 为 23），不再是降级时的 4。
	f.step("ACT-WAK-04 唤醒期间该 delegate token 按自己的级别与档位判定，不降级", func(t *testing.T) {
		if st, _ := f.runState(run1); st != "running" {
			t.Fatalf("运行应仍未结束: %s", st)
		}
		f.apaEnv(f.DELO, 0, nil, "item", "update", d1, "--title", "WAK-D1 edited during wake", "--reason", "wake")
		f.delAnswer(d1, 23)
		if ph := f.phase(d1); ph != "needs_input" {
			t.Errorf("被拒绝的代答不应改变事项，阶段 = %s", ph)
		}
		f.webOK("POST", "/items/"+d2+"/decide", `{"choice":"A"}`, 200)
		if ph := f.phase(d2); ph == "needs_input" {
			t.Errorf("本人在 Web 的决定应生效，事项仍是 needs_input")
		}
	})

	f.step("ACT-WAK-05 唤醒回合里所属 Agent 的钥匙按后台口径判，代答随它的权限卡", func(t *testing.T) {
		out, _ := f.asAgent(key, 0, "whoami")
		contains(t, "唤醒运行在途时的 whoami", out, `"unattended":true`)
		out, _ = f.asAgent(key, 0, "context", "--scope", "item")
		contains(t, "后台口径下的 context（默认读在途运行的目标事项）", out, i1)
		out, _ = f.asAgent(key, 0, "context", "--scope", "item", "--item", child)
		contains(t, "后台口径下的 context（白名单内的挂靠消息）", out, child, mAlice)
		lacks(t, "后台口径下的 context（白名单外的挂靠消息不出现）", out, mBob)
		if all := f.webOK("GET", "/items/"+child+"/messages", "", 200); !strings.Contains(all, mBob) {
			t.Errorf("白名单外的消息本人在 Web 仍应可见: %s", all)
		}
		f.asAgent(key, 23, "decide", d1, "--option", "A") // 所属 Agent 没开"替我拍板"
		cred := f.credentialOf(key)
		rej := f.waitEvent("所属 Agent 的钥匙被拒的代答", func(e event) bool { return e.Type == "command.rejected" && e.Object == d1 && e.Actor.Principal == cred })
		if rej.Payload["exit"] != float64(23) {
			t.Errorf("拒绝记录应带退出码 23: %s", rej.Raw)
		}
		if ph := f.phase(d1); ph != "needs_input" {
			t.Errorf("决策不应被回答: %s", ph)
		}
	})

	f.step("ACT-WAK-06 回执后运行成功结束、租约标记释放", func(t *testing.T) {
		f.asAgent(key, 0, "report", i1, "--outcome", "done", "--summary", "完成", "--link", "https://example.invalid/acc/result/1")
		if ph := f.phase(i1); ph != "done" {
			t.Errorf("WAK-I1 应转 done: %s", ph)
		}
		f.waitRunState(run1, "succeeded")
		f.waitEvent("租约释放", ofRun("wake.lease_released", run1))
		f.delAnswer(d1, 23) // 与唤醒期间相同：未归属 Agent，只整理（23）
		out, _ := f.asAgent(key, 0, "whoami")
		contains(t, "运行结束后的 whoami（钥匙照常可用，不再按后台口径）", out, `"unattended":false`)
	})

	// 2026-11-20 改写：超时是运行故障（事件），事项阶段不变、不挂问题；租约照样释放。
	// 2026-11-24 改写：超时也写 wake.lease_released；租约期间判定不变；后台运行时限统一为全局默认 4 小时（14400s），不再按模板分。
	f.step("ACT-WAK-07 运行超时也释放租约，事项阶段不变", func(t *testing.T) {
		i2 := f.tagged("WAK-I2", "acc-wake-short")
		r := f.waitRun(i2)
		if r.Launch != "wake" || r.Timeout != 14400 {
			t.Fatalf("后台运行超时应统一为默认 4 小时（14400s）: %+v", r)
		}
		if d := f.gatewayClaim(f.DELO, 5); d == nil || d.Run != r.ID { // 领取即记租约
			t.Fatalf("应领到 WAK-I2 的唤醒投递: %+v", d)
		}
		f.waitEvent("WAK-I2 的租约", ofRun("wake.lease_opened", r.ID))
		d3 := dec[2]
		f.delAnswer(d3, 23) // 租约内也按自己的档位
		f.TCAdvance(14460)  // 不回执，推进 4 小时 1 分钟（测试时钟）
		f.waitRunState(r.ID, "timeout")
		f.waitEvent("超时后租约释放", ofRun("wake.lease_released", r.ID))
		if ph := f.phase(i2); ph != "open" {
			t.Errorf("超时后 WAK-I2 应留在 open（运行故障不是问题）: %s", ph)
		}
		f.delAnswer(d3, 23)
	})

	f.step("ACT-WAK-08 worker token 领取不记租约", func(t *testing.T) {
		i3 := f.tagged("WAK-I3", "acc-wake")
		r := f.waitRun(i3)
		if d := f.gatewayClaim(f.WRK, 5); d == nil || d.Run != r.ID {
			t.Fatalf("WRK 应领到 WAK-I3 的唤醒投递: %+v", d)
		}
		d4 := dec[3]
		f.delAnswer(d4, 23) // DELO 按自己的档位判定（只整理：23）
		time.Sleep(time.Second)
		if n := len(f.findEvents(ofRun("wake.lease_opened", r.ID))); n != 0 {
			t.Errorf("worker token 领取不应记租约，实际 %d 条 wake.lease_opened", n)
		}
		for _, tok := range []string{f.WRK, f.OBS, f.DELO} {
			if res := f.APIRaw("POST", "/v1/runs/"+r.ID+"/credential", "", tok); res.Code != 404 {
				t.Errorf("换取运行凭据的路由应不存在: HTTP %d", res.Code)
			}
		}
		f.asAgent(key, 0, "report", i3, "--outcome", "done", "--summary", "完成", "--link", "https://example.invalid/acc/result/3")
		f.waitRunState(r.ID, "succeeded")
	})

	f.step("ACT-WAK-09 唤醒回合需要本人时转 needs_input，不直接打扰", func(t *testing.T) {
		i4 := f.tagged("WAK-I4", "acc-wake")
		r := f.waitRun(i4)
		f.asAgent(key, 0, "ask", i4, "--class", "owner.tradeoff", "--question", "要继续吗", "--option", "yes=是", "--option", "no=否")
		if ph := f.phase(i4); ph != "needs_input" {
			t.Fatalf("ask 后事项应转 needs_input: %s", ph)
		}
		f.waitRunState(r.ID, "succeeded")
		// 决策投递由触达按打扰策略产出（路由到渠道 acc-chan），不经唤醒通道。
		if d := f.gatewayClaim(f.DELO, 1); d != nil && d.Class == "decision" {
			t.Errorf("决策投递不应走唤醒通道: %s", d.Raw)
		}
		if !f.WaitFor(90*time.Second, func() bool {
			for _, m := range bot.Sent() {
				if strings.Contains(m.Text, "WAK-I4") && strings.Contains(m.Text, "要继续吗") {
					return true
				}
			}
			return false
		}) {
			t.Error("触达应按打扰策略把这条决策送到渠道")
		}
	})
}
