package main

import (
	"bytes"
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"
)

const (
	modulePath = "github.com/xiaohei-info/awesome-personal-agent"
	outcallDir = "kernel/outcall" // 唯一外呼出口
	clockDir   = "kernel/clock"   // 唯一允许直接取系统时间的包
	// 连接插件（§3、§4.4）：内核不 import 它们；凭据明文只在外呼调用器里解出；渠道发送只经渠道发送器。
	connectorsDir = "connectors"
	secretsDir    = "kernel/secrets"
	senderDir     = "kernel/channel"
	connPkg       = modulePath + "/" + outcallDir + "/conn"
	baselineDir   = "tests/e2e/baseline"
)

// 内核（外呼调用器除外）禁止的网络与子进程库；net/url 等纯解析包不发起外呼，放行。
var (
	bannedExact    = map[string]bool{"net": true, "syscall": true, "os/exec": true}
	bannedPrefixes = []string{"net/", "golang.org/x/net", "google.golang.org/grpc", "nhooyr.io/websocket"}
	allowedNet     = map[string]bool{"net/url": true, "net/netip": true}
)

// 具体产品名（小写单词）。harness 名同时约束 sources/ext/packs。
var (
	// 设计点名的 harness；Pi、Cursor 词太通用（cursor 还是游标），有意不列入。
	harnessNames = []string{"hermes", "claude", "codex", "dsh", "gemini", "opencode", "openclaw"}
	productNames = append([]string{"telegram", "openai", "anthropic", "himalaya", "gog",
		"slack", "discord", "feishu", "lark", "dingtalk", "wechat", "github", "typesafe", "jev", "bark"}, harnessNames...)
)

// protocolLiterals 是模型协议契约里带厂商名的固定字面量（设计 §5.3）：只在 kernel/outcall/model 里、按整串精确匹配放行。
// 协议契约须写全，这类请求头名换不掉；放行只到这一串，其余字符串照旧受产品名规则约束。
var protocolLiterals = map[string]bool{"anthropic-version": true}

const modelDir = outcallDir + "/model"

// retiredIdentity 与 retiredAddress 是决定 122 取消的环境变量与标记；protectedTest 判断不扫的测试与文档。
var (
	retiredIdentity = regexp.MustCompile(`\bAPA_(RUN|RUN_CONTEXT|RUN_CREDENTIAL_FILE|SESSION|HARNESS|PROJECT)\b|X-APA-Harness|\.apa-run\b`)
	retiredAddress  = regexp.MustCompile(`\bAPA_(URL|TOKEN)\b`)
)

func testOrDoc(rel string) bool {
	return strings.HasSuffix(rel, "_test.go") || strings.HasSuffix(rel, ".md") || strings.Contains(rel, "/tests/") ||
		strings.Contains(rel, "/testdata/") || strings.HasSuffix(rel, ".test.mjs")
}

// Violation 是一条红线违规。
type Violation struct {
	Rule string
	File string // 相对仓库根，斜杠分隔
	Line int
	Msg  string
}

func (v Violation) String() string {
	return fmt.Sprintf("%s:%d: [%s] %s", v.File, v.Line, v.Rule, v.Msg)
}

// Check 扫描 root 下的 kernel/、api/、cli/（Go 非测试文件）、sources/ext/packs/ 与 tests/（e2e TestMain），缺失的目录视为无代码。
func Check(root string) ([]Violation, error) {
	var vs []Violation
	err := walk(root, "kernel", func(rel string, data []byte) error {
		if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
			return nil
		}
		got, err := checkKernelFile(rel, data)
		vs = append(vs, got...)
		return err
	})
	if err != nil {
		return nil, err
	}
	// 生产代码取时间只经 kernel/clock：api、cli 与 kernel 里不得直接引用 time.Now（含 Since/Until）。
	// 问题类别（§7.2）的字符串只写在 kernel/domain 的枚举定义里，其余代码引用常量。
	for _, dir := range []string{"kernel", "api", "cli"} {
		err := walk(root, dir, func(rel string, data []byte) error {
			if !strings.HasSuffix(rel, ".go") || strings.HasSuffix(rel, "_test.go") {
				return nil
			}
			if rel != askClassFile {
				got, err := checkAskClassLiterals(rel, data)
				if err != nil {
					return err
				}
				vs = append(vs, got...)
			}
			if strings.HasPrefix(rel, clockDir+"/") {
				return nil
			}
			got, err := checkTimeNow(rel, data)
			vs = append(vs, got...)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	for _, dir := range []string{"sources", "ext", "packs", connectorsDir} {
		err := walk(root, dir, func(rel string, data []byte) error {
			if bytes.IndexByte(data, 0) >= 0 { // 二进制文件
				return nil
			}
			for i, line := range strings.Split(string(data), "\n") {
				if n := firstName(line, harnessNames); n != "" {
					vs = append(vs, Violation{"harness-name", rel, i + 1, "harness 名 " + n + " 只允许出现在 plugins/<harness>"})
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	got, err := checkBaselineTestMain(root)
	if err != nil {
		return nil, err
	}
	vs = append(vs, got...)
	// 身份不经环境变量（决定 122）：已取消的运行身份、会话与项目变量、PATH 运行标记和自报 harness 头不得回到代码里；
	// 旧的地址与钥匙变量只允许出现在 CLI（见到即拒绝的那一处与它的说明）。测试、文档不扫。
	for _, dir := range []string{"kernel", "api", "cli", "ext", "sources", "plugins"} {
		err := walk(root, dir, func(rel string, data []byte) error {
			if testOrDoc(rel) || bytes.IndexByte(data, 0) >= 0 {
				return nil
			}
			for i, line := range strings.Split(string(data), "\n") {
				if m := retiredIdentity.FindString(line); m != "" {
					vs = append(vs, Violation{"retired-identity", rel, i + 1, m + " 已取消（决定 122）：身份只经钥匙文件与 --as/--session"})
				} else if m := retiredAddress.FindString(line); m != "" && !strings.HasPrefix(rel, "cli/") {
					vs = append(vs, Violation{"retired-identity", rel, i + 1, m + " 只允许出现在 CLI 的拒绝处（决定 122）"})
				}
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	got, err = checkFlowStepPrompts(root)
	if err != nil {
		return nil, err
	}
	vs = append(vs, got...)
	// 插件只搬运内核渲染好的文字（§11.6，决定 113）：把文字放进会话的插件模块（常驻说明、每轮注入、推送）里不写给人或 Agent 看的句子。
	err = walk(root, "plugins", func(rel string, data []byte) error {
		if !strings.HasSuffix(rel, ".py") || strings.Contains(rel, "/tests/") || !injectingModule(rel) {
			return nil
		}
		vs = append(vs, checkPluginText(rel, data)...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Slice(vs, func(i, j int) bool {
		if vs[i].File != vs[j].File {
			return vs[i].File < vs[j].File
		}
		return vs[i].Line < vs[j].Line
	})
	return vs, nil
}

func walk(root, dir string, fn func(rel string, data []byte) error) error {
	base := filepath.Join(root, dir)
	if _, err := os.Stat(root); err != nil {
		return err
	}
	if _, err := os.Stat(base); os.IsNotExist(err) {
		return nil
	}
	return filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		return fn(filepath.ToSlash(rel), data)
	})
}

func checkKernelFile(rel string, data []byte) ([]Violation, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}
	inOutcall := rel == outcallDir || strings.HasPrefix(rel, outcallDir+"/")
	usesConn := false
	for _, im := range f.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == connPkg {
			usesConn = true
		}
	}
	var vs []Violation
	add := func(rule string, pos token.Pos, msg string) {
		vs = append(vs, Violation{rule, rel, fset.Position(pos).Line, msg})
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.ImportSpec:
			p, _ := strconv.Unquote(x.Path.Value)
			if !inOutcall && bannedImport(p) {
				add("kernel-import", x.Pos(), "内核只能经 "+outcallDir+" 外呼，禁止 import "+p)
			}
			if p == modulePath+"/"+connectorsDir || strings.HasPrefix(p, modulePath+"/"+connectorsDir+"/") {
				add("kernel-connectors", x.Pos(), "内核不 import 连接插件，由装配方交给外呼调用器: "+p)
			}
			if name := firstName(importWords(p), productNames); name != "" {
				add("kernel-name", x.Pos(), "内核 import 出现产品名 "+name+": "+p)
			}
		case *ast.SelectorExpr:
			if x.Sel.Name == "Reveal" && !inOutcall && !strings.HasPrefix(rel, secretsDir+"/") {
				add("kernel-secrets", x.Pos(), "凭据明文只允许外呼调用器（"+outcallDir+"）解出")
			}
			if x.Sel.Name == "Send" && usesConn && !inOutcall && !strings.HasPrefix(rel, senderDir+"/") {
				add("kernel-send", x.Pos(), "渠道发送只经渠道发送器（"+senderDir+"）")
			}
		case *ast.Ident:
			if name := firstName(x.Name, productNames); name != "" {
				add("kernel-name", x.Pos(), "内核标识符出现产品名 "+name+": "+x.Name)
			}
		case *ast.BasicLit:
			if x.Kind == token.STRING {
				if s, err := strconv.Unquote(x.Value); err == nil && protocolLiterals[s] && strings.HasPrefix(rel, modelDir+"/") {
					return true
				}
				if name := firstName(strings.ReplaceAll(x.Value, modulePath, ""), productNames); name != "" {
					add("kernel-name", x.Pos(), "内核字符串出现产品名 "+name)
				}
			}
		}
		return true
	})
	return vs, nil
}

func bannedImport(p string) bool {
	if allowedNet[p] || strings.HasPrefix(p, modulePath) {
		return false
	}
	if bannedExact[p] {
		return true
	}
	for _, pre := range bannedPrefixes {
		if strings.HasPrefix(p, pre) {
			return true
		}
	}
	return false
}

// importWords 去掉自身模块前缀和域名段，避免 github.com 之类被当成产品名。
func importWords(p string) string {
	if p == modulePath || strings.HasPrefix(p, modulePath+"/") {
		return ""
	}
	if i := strings.Index(p, "/"); i > 0 && strings.Contains(p[:i], ".") {
		p = p[i:]
	}
	return p
}

// firstName 把文本拆成小写单词（驼峰、下划线、连字符、点、斜杠均为分隔），相邻单词拼接后也参与比较，返回第一个命中的名字。
func firstName(s string, names []string) string {
	s = strings.ReplaceAll(s, modulePath, "")
	ws := words(s)
	for i := range ws {
		// 相邻单词拼接后再比较，覆盖 OpenAI、DingTalk 这类驼峰写法的单个品牌词。
		w := ""
		for j := i; j < len(ws) && j < i+3; j++ {
			w += ws[j]
			for _, n := range names {
				if w == n {
					return n
				}
			}
		}
	}
	return ""
}

func words(s string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(s)
	for i, r := range rs {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && len(cur) > 0 &&
			(unicode.IsLower(rs[i-1]) || (i+1 < len(rs) && unicode.IsLower(rs[i+1]))):
			flush() // fooBar、HTTPServer → foo|bar、http|server
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	return out
}

// checkTimeNow 报告 time.Now / time.Since / time.Until 的任何引用（调用或当作函数值）。
// askClassFile 是问题类别枚举的定义处（domain.AskClass，§7.2）。
const askClassFile = "kernel/domain/askclass.go"

// askClassLiterals 是问题类别里不会与别的词撞上的字符串（deploy、release、spend 是常用词，不列入）。
var askClassLiterals = map[string]bool{
	"work.fix": true, "work.approach": true, "work.retry": true, "work.nit": true, "work.routine": true,
	"owner.accept.review": true, "owner.accept.proposal": true, "owner.accept.result": true, "owner.close": true, "owner.scope": true,
	"owner.tradeoff": true, "push_branch": true, "merge_own": true, "merge_external": true, "notify_external": true,
	"send_as_owner": true, "config_change": true, "delete_data": true,
}

// checkAskClassLiterals 找出写死问题类别字符串的字面量：类别新增或改名只改枚举一处（§7.2），其余代码引用常量。
func checkAskClassLiterals(rel string, data []byte) ([]Violation, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}
	var vs []Violation
	ast.Inspect(f, func(n ast.Node) bool {
		if lit, ok := n.(*ast.BasicLit); ok && lit.Kind == token.STRING {
			if v, err := strconv.Unquote(lit.Value); err == nil && askClassLiterals[v] {
				vs = append(vs, Violation{"ask-class-literal", rel, fset.Position(lit.Pos()).Line,
					"问题类别 " + v + " 只写在 " + askClassFile + "，这里引用 domain.AskClass 常量"})
			}
		}
		return true
	})
	return vs, nil
}

func checkTimeNow(rel string, data []byte) ([]Violation, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, rel, data, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", rel, err)
	}
	name := "" // time 包在本文件里的名字
	for _, im := range f.Imports {
		if p, _ := strconv.Unquote(im.Path.Value); p == "time" {
			name = "time"
			if im.Name != nil {
				name = im.Name.Name
			}
		}
	}
	if name == "" || name == "_" || name == "." {
		return nil, nil
	}
	var vs []Violation
	ast.Inspect(f, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok {
			if id, ok := sel.X.(*ast.Ident); ok && id.Name == name && id.Obj == nil {
				switch sel.Sel.Name {
				case "Now", "Since", "Until":
					vs = append(vs, Violation{"time-now", rel, fset.Position(sel.Pos()).Line,
						"生产代码取时间须经 " + clockDir + ".Now，禁止直接用 time." + sel.Sel.Name})
				}
			}
		}
		return true
	})
	return vs, nil
}

// checkBaselineTestMain：tests/ 下 import 了 e2e baseline 的每个包都要有调 baseline.Run 的 TestMain。
// 缺了它，baseline 拉起的看管进程会把测试再跑一遍、再拉起看管，无限递归（baseline 运行时也会拒绝，这里提前在 CI 拦下）。
// testdata 里的反例包不进 go test ./...，跳过。
func checkBaselineTestMain(root string) ([]Violation, error) {
	type pkg struct {
		uses               string // 第一个 import baseline 的文件
		testMain, callsRun bool
	}
	pkgs := map[string]*pkg{}
	err := walk(root, "tests", func(rel string, data []byte) error {
		if !strings.HasSuffix(rel, ".go") || strings.Contains("/"+rel, "/testdata/") {
			return nil
		}
		dir := filepath.ToSlash(filepath.Dir(rel))
		f, err := parser.ParseFile(token.NewFileSet(), rel, data, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse %s: %w", rel, err)
		}
		p := pkgs[dir]
		if p == nil {
			p = &pkg{}
			pkgs[dir] = p
		}
		name := "" // baseline 在本文件里的名字；baseline 包内部直接调 Run
		if dir == baselineDir {
			p.uses = cmp.Or(p.uses, rel)
		}
		for _, im := range f.Imports {
			if path, _ := strconv.Unquote(im.Path.Value); path == modulePath+"/"+baselineDir {
				p.uses, name = cmp.Or(p.uses, rel), "baseline"
				if im.Name != nil {
					name = im.Name.Name
				}
			}
		}
		for _, d := range f.Decls {
			if fn, ok := d.(*ast.FuncDecl); ok && fn.Name.Name == "TestMain" && fn.Recv == nil {
				p.testMain = true
			}
		}
		ast.Inspect(f, func(n ast.Node) bool { // TestMain 可经本包的包装函数调 Run
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			switch x := call.Fun.(type) {
			case *ast.SelectorExpr:
				if id, ok := x.X.(*ast.Ident); ok && name != "" && id.Name == name && x.Sel.Name == "Run" {
					p.callsRun = true
				}
			case *ast.Ident:
				if dir == baselineDir && x.Name == "Run" {
					p.callsRun = true
				}
			}
			return true
		})
		return nil
	})
	var vs []Violation
	for _, p := range pkgs {
		if p.uses != "" && !(p.testMain && p.callsRun) {
			vs = append(vs, Violation{"e2e-testmain", p.uses, 1, "测试包用到 baseline 却没有 TestMain 调 baseline.Run：加 func TestMain(m *testing.M) { os.Exit(baseline.Run(m)) }"})
		}
	}
	return vs, err
}

// ledgerRead 匹配读账本的 apa 命令与同名工具：apa item / material / project / flow 的读子命令，以及 apa context、
// apa search、apa why、apa pending。写回类子命令（item update、material commit、flow report 等）由跨机模板改写成
// 返回的 JSON，离线无状态的 apa flow validate-turn 不读账本，都不在其列。
var ledgerRead = regexp.MustCompile(`\bapa[ _](?:` +
	`item[ _](?:show|list|thread|body|messages)|material[ _](?:show|get|list)|project[ _](?:show|list|repos)|` +
	`flow[ _](?:show|list|obligations|units|budget)|context|search|why|pending)\b`)

// stepTurnPrompt 是环节回合协议：跨机回合把它与环节说明原样包进 step-turn-remote（kernel/proactive/flow.Service.prompt）。
const stepTurnPrompt = "step-turn"

// checkFlowStepPrompts：跨机零钥匙（工程规范 M2）。会发给别的机器上执行者的模板——各包 prompts/ 下名字含 remote 的
// 跨机模板、声明了剧本的包里的环节回合协议 step-turn 与剧本环节引用的环节说明——不得写读账本的 apa 命令：跨机回合
// 那台机器上没有 APA，资料一律经回合说明与随行文件给到。协调者回合 coordinator-turn 不跨机，不在其列。
func checkFlowStepPrompts(root string) ([]Violation, error) {
	targets := map[string]bool{} // 相对仓库根的模板路径
	err := walk(root, "packs", func(rel string, data []byte) error {
		dir, base := filepath.ToSlash(filepath.Dir(rel)), filepath.Base(rel)
		switch {
		case filepath.Base(dir) == "prompts" && strings.HasSuffix(base, ".md") && strings.Contains(base, "remote"):
			targets[rel] = true
		case base == "pack.yaml":
			var pk struct {
				Playbooks []struct {
					Steps []struct {
						Brief string `yaml:"brief"`
					} `yaml:"steps"`
				} `yaml:"playbooks"`
			}
			if err := yaml.Unmarshal(data, &pk); err != nil {
				return fmt.Errorf("parse %s: %w", rel, err)
			}
			if len(pk.Playbooks) == 0 {
				return nil
			}
			names := []string{stepTurnPrompt}
			for _, pb := range pk.Playbooks {
				for _, s := range pb.Steps {
					if s.Brief != "" {
						names = append(names, strings.TrimSuffix(s.Brief, ".md"))
					}
				}
			}
			for _, n := range names {
				p := dir + "/prompts/" + n + ".md"
				if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(p))); err == nil {
					targets[p] = true
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var vs []Violation
	for rel := range targets {
		data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return nil, err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if m := ledgerRead.FindString(line); m != "" {
				vs = append(vs, Violation{"crosshost-ledger-read", rel, i + 1,
					m + "：跨机回合没有 APA 钥匙，环节模板不写读账本的 apa 命令，资料经回合说明与随行文件给到（工程规范 M2）"})
			}
		}
	}
	return vs, nil
}

// injectingModule 报告插件文件是否是把文字放进会话的模块入口：plugins/<harness>/{core,inject,wake}/ 下的 .py，
// 准备度说明（readiness.py：Web 上"还缺什么"的提示，不进会话）除外。
func injectingModule(rel string) bool {
	parts := strings.Split(rel, "/")
	return len(parts) >= 4 && parts[0] == "plugins" && (parts[2] == "core" || parts[2] == "inject" || parts[2] == "wake") &&
		parts[len(parts)-1] != "readiness.py"
}

// checkPluginText 找出字符串字面量里的中文句子：规则与给人看的文字只在内核的 injection 包里。
// 注释与文档字符串里的说明不算；判定按行，足够守住"不在插件里写一段转述规则"这条线。
func checkPluginText(rel string, data []byte) []Violation {
	var vs []Violation
	inDoc := false
	for i, line := range strings.Split(string(data), "\n") {
		l := strings.TrimSpace(line)
		if n := strings.Count(l, `"""`); n == 1 {
			inDoc = !inDoc
			continue
		} else if n >= 2 || inDoc || strings.HasPrefix(l, "#") {
			continue
		}
		if j := strings.Index(l, " #"); j >= 0 {
			l = l[:j]
		}
		if cjkLiteral(l) {
			vs = append(vs, Violation{"plugin-rule-text", rel, i + 1, "插件里不写给人或 Agent 看的文字：放进 packs/injection，由内核渲染后下发"})
		}
	}
	return vs
}

// cjkLiteral 报告这一行的某个引号字面量里有没有汉字。
func cjkLiteral(l string) bool {
	quote := rune(0)
	for _, r := range l {
		switch {
		case quote == 0 && (r == '"' || r == '\''):
			quote = r
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0 && unicode.Is(unicode.Han, r):
			return true
		}
	}
	return false
}
