// Package isolation 让测试进程连不上本机线上的 APA：测试常在委派运行里跑，进程继承了那次运行的 APA_RUN_CONTEXT
// 与 PATH 上的运行标记，CLI 会按运行上下文改连线上内核并带上运行凭据（cli/client.withRunContext）。
// 拉起 apa 的测试包在 TestMain 里先调 Main（或 Scrub），起实例与调 CLI 的公共入口再用 Check 拒绝可疑的环境。
// 只用于测试，不得被 apa 二进制或内核代码导入。
package isolation

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
)

// runMark 与 cli/client.runMark、kernel/outcall/proc.RunMark 同一约定（§7.7）。
const runMark = ".apa-run"

// knob 是测试自己的开关，不是 CLI 或内核读的变量，清理时保留。
var knob = regexp.MustCompile(`^APA_(E2E_|TEST_|CONFORMANCE_|V[0-9]+_(BIN|PLUGIN)$)`)

// Main 清理环境后跑测试，结束时删掉为本进程准备的临时 APA_HOME。
func Main(m *testing.M) int {
	home, err := Scrub()
	if err != nil {
		fmt.Fprintln(os.Stderr, "isolation:", err)
		return 2
	}
	defer os.RemoveAll(home)
	return m.Run()
}

// Scrub 清掉本进程继承的 APA_ 变量（测试开关除外）与 PATH 上的运行标记，并把 APA_HOME 设为新建的临时目录，
// 让之后拉起、只继承 os.Environ() 的子进程也落不到 ~/.apa。返回该临时目录。
func Scrub() (string, error) {
	for _, kv := range os.Environ() {
		k, _, _ := strings.Cut(kv, "=")
		if strings.HasPrefix(k, "APA_") && !knob.MatchString(k) {
			os.Unsetenv(k)
		}
	}
	os.Setenv("PATH", StripRunMark(os.Getenv("PATH")))
	home, err := os.MkdirTemp("", "apa-test-home-")
	if err != nil {
		return "", err
	}
	os.Setenv(config.EnvHome, home)
	return home, nil
}

// Env 返回 os.Environ() 去掉 APA_ 变量（测试开关除外）与运行标记后，再追加 extra（"K=V"）的结果；
// 结果先经 Check，不过关就返回错误，调用方不得拉起进程。
func Env(extra ...string) ([]string, error) {
	var env []string
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		switch {
		case strings.HasPrefix(k, "APA_") && !knob.MatchString(k):
		case k == "PATH":
			env = append(env, "PATH="+StripRunMark(v))
		default:
			env = append(env, kv)
		}
	}
	env = append(env, extra...)
	return env, Check(env)
}

// Check 拒绝会连到线上的环境：带运行上下文或运行身份、PATH 带运行标记、APA_HOME 不在系统临时目录下、
// APA_URL 指向本机的默认监听端口（线上内核默认就在那里，§17）。同名变量按最后一个生效，与 exec 一致。
func Check(env []string) error {
	last := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		last[k] = v
	}
	for _, k := range []string{"APA_RUN_CONTEXT", "APA_RUN", "APA_RUN_CREDENTIAL_FILE"} {
		if last[k] != "" {
			return fmt.Errorf("测试环境带 %s，CLI 会改用运行身份连到它指向的内核；先 unset", k)
		}
	}
	if StripRunMark(last["PATH"]) != last["PATH"] {
		return fmt.Errorf("测试环境的 PATH 带运行标记 %s，CLI 会按运行模式处理；先去掉", runMark)
	}
	if err := tempHome(last[config.EnvHome]); err != nil {
		return err
	}
	if u := last["APA_URL"]; u != "" && LivePort(u) {
		return fmt.Errorf("测试环境的 APA_URL=%s 是线上内核的默认地址；测试实例只用空闲端口", u)
	}
	return nil
}

func tempHome(home string) error {
	if home == "" {
		return fmt.Errorf("测试环境没有 APA_HOME，CLI 会落到 ~/.apa；先设成临时目录")
	}
	tmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return err
	}
	// APA_HOME 可能还没建（init 之前），按已存在的最近一级父目录解析符号链接（macOS 的 /var 指向 /private/var）。
	p, rest := filepath.Clean(home), ""
	for {
		if r, err := filepath.EvalSymlinks(p); err == nil {
			p = filepath.Join(r, rest)
			break
		}
		parent := filepath.Dir(p)
		if parent == p {
			break
		}
		rest, p = filepath.Join(filepath.Base(p), rest), parent
	}
	if rel, err := filepath.Rel(tmp, p); err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return fmt.Errorf("测试环境的 APA_HOME=%s 不在系统临时目录 %s 下，拒绝运行", home, tmp)
	}
	return nil
}

// LivePort 报告 rawURL 是否指向本机上线上内核的默认监听端口（config.Default().Listen）。
func LivePort(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	_, live, _ := net.SplitHostPort(config.Default().Listen)
	return u.Port() == live && loopbackHost(u.Hostname())
}

func loopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// StripRunMark 去掉 PATH 里的运行标记目录。
func StripRunMark(path string) string {
	var keep []string
	for _, p := range filepath.SplitList(path) {
		if filepath.Base(p) != runMark {
			keep = append(keep, p)
		}
	}
	return strings.Join(keep, string(os.PathListSeparator))
}
