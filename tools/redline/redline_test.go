package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// write 在临时仓库里按相对路径写入 fixture 文件。
func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func rules(t *testing.T, root string) []string {
	t.Helper()
	vs, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, v := range vs {
		out = append(out, v.Rule+" "+v.File)
	}
	return out
}

func has(got []string, want string) bool {
	for _, g := range got {
		if g == want {
			return true
		}
	}
	return false
}

func TestCleanRepoPasses(t *testing.T) {
	root := t.TempDir()
	// 自身模块路径含 github，不得被当作产品名；非 kernel 区域和测试文件不受 kernel 规则约束。
	write(t, root, "kernel/ledger/ledger.go", `package ledger

import (
	"database/sql"
	"net/url"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/clock"
)

var _ = sql.ErrNoRows
var _, _ = url.Parse, clock.Now
`)
	write(t, root, "kernel/ledger/ledger_test.go", "package ledger\nimport _ \"net/http/httptest\"\n")
	write(t, root, "api/api.go", "package api\nimport _ \"net/http\"\n")
	write(t, root, "plugins/hermes/plugin.yaml", "harness: hermes\n")
	write(t, root, "ext/telegram/main.go", "package main\n")
	if got := rules(t, root); len(got) != 0 {
		t.Fatalf("unexpected violations: %v", got)
	}
}

func TestKernelNetworkAndProcessImports(t *testing.T) {
	for _, imp := range []string{"net", "net/http", "net/rpc", "os/exec", "syscall", "golang.org/x/net/http2", "google.golang.org/grpc"} {
		root := t.TempDir()
		write(t, root, "kernel/ledger/x.go", "package ledger\nimport _ \""+imp+"\"\n")
		if got := rules(t, root); !has(got, "kernel-import kernel/ledger/x.go") {
			t.Errorf("import %q not caught: %v", imp, got)
		}
	}
}

func TestOutcallMayImportNetworkButNotProductNames(t *testing.T) {
	root := t.TempDir()
	write(t, root, "kernel/outcall/call.go", "package outcall\nimport (\n\t_ \"net/http\"\n\t_ \"os/exec\"\n)\n")
	if got := rules(t, root); len(got) != 0 {
		t.Fatalf("outcall must be exempt: %v", got)
	}
	write(t, root, "kernel/outcall/vendor.go", "package outcall\nconst TelegramURL = \"x\"\n")
	if got := rules(t, root); !has(got, "kernel-name kernel/outcall/vendor.go") {
		t.Fatalf("outcall still bound by name rule: %v", got)
	}
}

// 协议头名只在模型外呼目录、按整串放行；别处或拼进更长的串仍是违规。
func TestProtocolHeaderLiteralOnlyInModelOutcall(t *testing.T) {
	root := t.TempDir()
	write(t, root, "kernel/outcall/model/m.go", "package model\nconst h = \"anthropic-version\"\n")
	if got := rules(t, root); len(got) != 0 {
		t.Fatalf("protocol header must be allowed in model outcall: %v", got)
	}
	write(t, root, "kernel/outcall/model/n.go", "package model\nconst u = \"anthropic-version-x\"\n")
	write(t, root, "kernel/inbound/i.go", "package inbound\nconst h = \"anthropic-version\"\n")
	got := rules(t, root)
	if !has(got, "kernel-name kernel/outcall/model/n.go") || !has(got, "kernel-name kernel/inbound/i.go") {
		t.Fatalf("exemption too wide: %v", got)
	}
}

func TestKernelProductNames(t *testing.T) {
	cases := map[string]string{
		"ident":   "package k\nfunc sendToHermes() {}\n",
		"snake":   "package k\nvar claude_code = 1\n",
		"string":  "package k\nvar s = \"openai\"\n",
		"import":  "package k\nimport _ \"example.com/x/telegram-bot\"\n",
		"package": "package codex\n",
	}
	for name, src := range cases {
		root := t.TempDir()
		write(t, root, "kernel/m/m.go", src)
		if got := rules(t, root); !has(got, "kernel-name kernel/m/m.go") {
			t.Errorf("%s not caught: %v", name, got)
		}
	}
}

func TestNameMatchIsWordBasedAndIgnoresOwnModule(t *testing.T) {
	root := t.TempDir()
	// "Adshare" 不含单词 dsh；自身模块路径含 github，仅作为域名与前缀被忽略。
	write(t, root, "kernel/m/m.go", "package m\nvar Adshare = \"github.com/xiaohei-info/awesome-personal-agent/kernel/x\"\n")
	if got := rules(t, root); len(got) != 0 {
		t.Fatalf("false positive: %v", got)
	}
}

func TestHarnessNamesInSourcesExtPacks(t *testing.T) {
	for _, f := range []string{"sources/mail/a.go", "ext/chan/b.yaml", "packs/base/pack.yaml"} {
		root := t.TempDir()
		write(t, root, f, "target: Hermes\n")
		if got := rules(t, root); !has(got, "harness-name "+f) {
			t.Errorf("%s not caught: %v", f, got)
		}
	}
}

func TestViolationReportsLine(t *testing.T) {
	root := t.TempDir()
	write(t, root, "packs/p/p.yaml", "a: 1\nb: codex\n")
	vs, err := Check(root)
	if err != nil || len(vs) != 1 || vs[0].Line != 2 || !strings.Contains(vs[0].String(), "packs/p/p.yaml:2") {
		t.Fatalf("got %v, %v", vs, err)
	}
}

func TestUnparsableKernelFileIsAnError(t *testing.T) {
	root := t.TempDir()
	write(t, root, "kernel/m/bad.go", "package m\nfunc (")
	if _, err := Check(root); err == nil {
		t.Fatal("expected parse error, not a silent pass")
	}
}

func TestRunExitCodes(t *testing.T) {
	root := t.TempDir()
	var sb strings.Builder
	if code := Run(root, &sb); code != 0 {
		t.Fatalf("empty repo: code %d", code)
	}
	write(t, root, "kernel/m/m.go", "package m\nimport _ \"os/exec\"\n")
	sb.Reset()
	if code := Run(root, &sb); code != 1 || !strings.Contains(sb.String(), "kernel/m/m.go:2") {
		t.Fatalf("code %d out %q", code, sb.String())
	}
	if code := Run(filepath.Join(root, "nope"), &sb); code != 2 {
		t.Fatalf("missing root: code %d", code)
	}
}

func TestOversizeFilesAreStillScanned(t *testing.T) {
	pad := strings.Repeat("// pad\n", 400000) // > 2 MiB
	root := t.TempDir()
	write(t, root, "kernel/m/big.go", "package m\n"+pad+"import _ \"os/exec\"\n")
	write(t, root, "packs/p/big.yaml", pad+"x: hermes\n")
	got := rules(t, root)
	if !has(got, "kernel-import kernel/m/big.go") || !has(got, "harness-name packs/p/big.yaml") {
		t.Fatalf("oversize violation bypassed: %v", got)
	}
}

func TestCamelCaseBrandNamesAreCaught(t *testing.T) {
	for _, id := range []string{"GitHubClient", "NewOpenAI", "DingTalkBot", "WeChatPay", "OPENAIKey"} {
		root := t.TempDir()
		write(t, root, "kernel/m/m.go", "package m\nvar "+id+" = 1\n")
		if got := rules(t, root); !has(got, "kernel-name kernel/m/m.go") {
			t.Errorf("%s not caught: %v", id, got)
		}
	}
}

func TestAllDesignHarnessNames(t *testing.T) {
	for _, n := range []string{"gemini", "opencode", "openclaw", "OpenCode", "OpenClaw"} {
		root := t.TempDir()
		write(t, root, "packs/p/p.yaml", "target: "+n+"\n")
		write(t, root, "kernel/m/m.go", "package m\nvar Use"+strings.ToUpper(n[:1])+n[1:]+" = 1\n")
		got := rules(t, root)
		if !has(got, "harness-name packs/p/p.yaml") || !has(got, "kernel-name kernel/m/m.go") {
			t.Errorf("%s not caught: %v", n, got)
		}
	}
}

func TestDirectTimeNowOutsideClockIsCaught(t *testing.T) {
	cases := map[string]string{
		"call":    "package m\nimport \"time\"\nvar _ = time.Now()\n",
		"value":   "package m\nimport \"time\"\nvar f = time.Now\n",
		"since":   "package m\nimport \"time\"\nvar _ = time.Since(time.Time{})\n",
		"until":   "package m\nimport \"time\"\nvar _ = time.Until(time.Time{})\n",
		"aliased": "package m\nimport t \"time\"\nvar _ = t.Now()\n",
	}
	for name, src := range cases {
		for _, f := range []string{"kernel/m/m.go", "api/m/m.go", "cli/m/m.go"} {
			root := t.TempDir()
			write(t, root, f, src)
			if got := rules(t, root); !has(got, "time-now "+f) {
				t.Errorf("%s in %s not caught: %v", name, f, got)
			}
		}
	}
}

func TestTimeNowAllowedInClockTestsAndNonProduction(t *testing.T) {
	root := t.TempDir()
	src := "package m\nimport \"time\"\nvar _ = time.Now()\n"
	write(t, root, "kernel/clock/provider.go", src)
	write(t, root, "kernel/m/m_test.go", src)
	write(t, root, "tests/e2e/x.go", src)
	write(t, root, "tools/release/x.go", src)
	// 另一个同名标识符（非 time 包）不算。
	write(t, root, "kernel/m/ok.go", "package m\nimport \"time\"\ntype c struct{}\nfunc (c) Now() time.Time { return time.Time{} }\nvar _ = c{}.Now()\n")
	if got := rules(t, root); len(got) != 0 {
		t.Fatalf("false positive: %v", got)
	}
}

// 连接插件的四条（§4.4）：内核不 import connectors/；connectors/ 不出现 harness 名；凭据明文只在外呼调用器解出；
// 渠道发送只经渠道发送器。插件目录里可以有厂商名。
func TestConnectorRules(t *testing.T) {
	root := t.TempDir()
	const m = "github.com/xiaohei-info/awesome-personal-agent"
	write(t, root, "kernel/attention/x.go", "package attention\nimport _ \""+m+"/connectors/sample\"\n")
	write(t, root, "connectors/sample/connector.yaml", "type: sample\n# 不要像 hermes 那样\n")
	write(t, root, "connectors/sample/sample.go", "package sample\n\nconst server = \"https://api.day.app\" // bark 厂商名只在插件里\n")
	write(t, root, "kernel/items/y.go", "package items\nfunc f(v interface{ Reveal() }) { v.Reveal() }\n")
	write(t, root, "kernel/outcall/conn/c.go", "package conn\nfunc f(v interface{ Reveal() }) { v.Reveal() }\n")
	write(t, root, "kernel/rules/z.go", "package rules\nimport conn \""+m+"/kernel/outcall/conn\"\nfunc f(c *conn.Caller) { c.Send(nil, conn.Target{}, conn.Message{}) }\n")
	write(t, root, "kernel/channel/s.go", "package channel\nimport conn \""+m+"/kernel/outcall/conn\"\nfunc f(c *conn.Caller) { c.Send(nil, conn.Target{}, conn.Message{}) }\n")
	got := rules(t, root)
	for _, want := range []string{"kernel-connectors kernel/attention/x.go", "harness-name connectors/sample/connector.yaml",
		"kernel-secrets kernel/items/y.go", "kernel-send kernel/rules/z.go"} {
		if !has(got, want) {
			t.Errorf("missing %q in %v", want, got)
		}
	}
	for _, bad := range []string{"kernel/outcall/conn/c.go", "kernel/channel/s.go", "connectors/sample/sample.go"} {
		for _, g := range got {
			if strings.HasSuffix(g, " "+bad) {
				t.Errorf("false positive: %s", g)
			}
		}
	}
}

// 用到 baseline 的测试包必须有调 baseline.Run 的 TestMain（可经包装函数）；testdata 里的反例包不查。
func TestBaselineTestMain(t *testing.T) {
	root := t.TempDir()
	imp := "import (\n\t\"testing\"\n\t\"os\"\n\tb \"github.com/xiaohei-info/awesome-personal-agent/tests/e2e/baseline\"\n)\n"
	write(t, root, "tests/e2e/missing/a_test.go", "package missing\n"+imp+"var _ = os.Exit\nfunc TestX(t *testing.T) { b.New(t) }\n")
	write(t, root, "tests/e2e/wrapped/a_test.go", "package wrapped\n"+imp+"func TestMain(m *testing.M) { os.Exit(run(m)) }\nfunc run(m *testing.M) int { return b.Run(m) }\n")
	write(t, root, "tests/e2e/baseline/testdata/neg/a_test.go", "package neg\n"+imp+"var _ = os.Exit\nfunc TestX(t *testing.T) { b.New(t) }\n")
	write(t, root, "tests/e2e/baseline/main_test.go", "package baseline\nimport (\"os\"; \"testing\")\nfunc TestMain(m *testing.M) { os.Exit(Run(m)) }\n")
	got := rules(t, root)
	if len(got) != 1 || got[0] != "e2e-testmain tests/e2e/missing/a_test.go" {
		t.Fatalf("got %v", got)
	}
}

// 插件只搬运内核渲染好的文字：放进会话的插件模块里出现中文字面量（转述规则之类）即违规；注释、文档字符串、
// 测试与准备度说明不算。
func TestPluginInjectingModulesCarryNoText(t *testing.T) {
	root := t.TempDir()
	write(t, root, "plugins/h/wake/__init__.py", "RELAY = (\"只把横线前的内容转给本人\")\n")
	write(t, root, "plugins/h/inject/__init__.py", "# 注释可以写中文\n\"\"\"\n文档字符串也可以\n\"\"\"\nx = d[\"text\"]  # 原样注入\n")
	write(t, root, "plugins/h/wake/readiness.py", "GAP = {\"zh\": \"还没启用\"}\n")
	write(t, root, "plugins/h/tests/wake/test_wake.py", "T = \"测试里的期望文字\"\n")
	got := rules(t, root)
	if !has(got, "plugin-rule-text plugins/h/wake/__init__.py") || len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

// 决定 122 取消的身份变量不得回到代码里；地址与钥匙变量只允许在 CLI；测试与文档不扫。
func TestRetiredIdentityVariables(t *testing.T) {
	root := t.TempDir()
	write(t, root, "kernel/a/a.go", "package a\nconst x = \"APA_RUN_CONTEXT\"\n")
	write(t, root, "plugins/p/lib/b.mjs", "const s = process.env.APA_SESSION\n")
	write(t, root, "api/c/c.go", "package c\n// read APA_TOKEN\n")
	write(t, root, "cli/client/refuse.go", "package client\nvar refused = []string{\"APA_URL\", \"APA_TOKEN\"}\n")
	write(t, root, "kernel/a/a_test.go", "package a\nconst y = \"APA_RUN\"\n")
	write(t, root, "plugins/p/README.md", "unset APA_URL and APA_SESSION\n")
	write(t, root, "plugins/p/tests/x.py", "env['APA_HARNESS'] = 'h'\n")
	got := rules(t, root)
	for _, f := range []string{"kernel/a/a.go", "plugins/p/lib/b.mjs", "api/c/c.go"} {
		if !has(got, "retired-identity "+f) {
			t.Errorf("%s not caught: %v", f, got)
		}
	}
	for _, f := range []string{"cli/client/refuse.go", "kernel/a/a_test.go", "plugins/p/README.md", "plugins/p/tests/x.py"} {
		if has(got, "retired-identity "+f) {
			t.Errorf("%s must not be flagged: %v", f, got)
		}
	}
}

// 问题类别的字符串只写在枚举定义处（§7.2）：别处写死字面量失败，测试文件与定义处放行。
func TestAskClassLiteralsOnlyInDomain(t *testing.T) {
	root := t.TempDir()
	write(t, root, "kernel/domain/askclass.go", "package domain\nconst ClassMergeOwn = \"merge_own\"\n")
	write(t, root, "kernel/decisions/route.go", "package decisions\nvar row = \"owner.close\"\n")
	write(t, root, "api/x/x.go", "package x\nvar ok = \"deploy\"\n")
	write(t, root, "cli/x/x_test.go", "package x\nvar fine = \"work.fix\"\n")
	got := rules(t, root)
	if !has(got, "ask-class-literal kernel/decisions/route.go") || len(got) != 1 {
		t.Fatalf("got %v", got)
	}
}

// 跨机零钥匙（工程规范 M2）：跨机模板、剧本包的 step-turn 与剧本环节引用的环节说明不得写读账本的 apa 命令；
// 写回类子命令与离线的 apa flow validate-turn 放行；协调者回合与没被剧本引用的模板不扫。
func TestCrossHostPromptsReadNoLedger(t *testing.T) {
	root := t.TempDir()
	write(t, root, "packs/f/pack.yaml", "name: f\nplaybooks:\n  - id: p\n    steps:\n      - {id: a, brief: design}\n      - {id: b, brief: review.md}\n      - {id: w, wait: release_train}\n")
	write(t, root, "packs/f/prompts/step-turn.md", "回合说明（也在 apa item show {item_id} 的正文里）\n")
	write(t, root, "packs/f/prompts/design.md", "ok\n读 apa_material_get 的结果\n")
	write(t, root, "packs/f/prompts/review.md", "跑 `apa flow validate-turn --context c --report r`；交 apa flow report {item_id} --file -\n")
	write(t, root, "packs/f/prompts/coordinator-turn.md", "用 apa item show <flow> 与 apa search 看背景\n")
	write(t, root, "packs/f/prompts/step-turn-remote.md", "不要 apa context，也不要 apa flow show\n")
	write(t, root, "packs/g/prompts/run-remote.md", "写回 spec（apa item update --spec）；提交材料（apa material commit）\n")
	write(t, root, "packs/h/pack.yaml", "name: h\n")
	write(t, root, "packs/h/prompts/step-turn.md", "apa why <id>\n")
	got := rules(t, root)
	for _, f := range []string{"packs/f/prompts/step-turn.md", "packs/f/prompts/design.md", "packs/f/prompts/step-turn-remote.md"} {
		if !has(got, "crosshost-ledger-read "+f) {
			t.Errorf("%s not caught: %v", f, got)
		}
	}
	for _, f := range []string{"packs/f/prompts/review.md", "packs/f/prompts/coordinator-turn.md", "packs/g/prompts/run-remote.md", "packs/h/prompts/step-turn.md"} {
		if has(got, "crosshost-ledger-read "+f) {
			t.Errorf("%s must not be flagged: %v", f, got)
		}
	}
	vs, _ := Check(root)
	n := 0
	for _, v := range vs {
		if v.File == "packs/f/prompts/step-turn-remote.md" {
			n++
		}
	}
	if n != 1 { // apa context 与 apa flow show 同在第 1 行，按行报一条
		t.Errorf("step-turn-remote: %d violations, want 1 per line", n)
	}
}
