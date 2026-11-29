package isolation

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 继承自委派运行的变量被清掉，测试开关留下，APA_HOME 换成临时目录。
func TestScrubDropsInheritedRunEnv(t *testing.T) {
	t.Setenv("APA_RUN_CONTEXT", "/x/run-credentials/run_1")
	t.Setenv("APA_URL", "http://127.0.0.1:7777")
	user, _ := os.UserHomeDir()
	t.Setenv("APA_HOME", filepath.Join(user, ".apa"))
	t.Setenv("APA_E2E_TEST_REPO", "file:///repo")
	t.Setenv("APA_V01_BIN", "/bin/old")
	t.Setenv("PATH", "/x/.apa-run"+string(os.PathListSeparator)+"/usr/bin")
	home, err := Scrub()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	for _, k := range []string{"APA_RUN_CONTEXT", "APA_URL"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s 没清掉: %q", k, v)
		}
	}
	if os.Getenv("APA_E2E_TEST_REPO") == "" || os.Getenv("APA_V01_BIN") == "" {
		t.Error("测试开关被清掉了")
	}
	if os.Getenv("PATH") != "/usr/bin" {
		t.Errorf("PATH 还带运行标记: %q", os.Getenv("PATH"))
	}
	if os.Getenv("APA_HOME") != home {
		t.Errorf("APA_HOME = %q，想要 %q", os.Getenv("APA_HOME"), home)
	}
	if err := Check(os.Environ()); err != nil {
		t.Errorf("清理后的环境应能通过: %v", err)
	}
}

func TestCheckRefusesLiveTargets(t *testing.T) {
	tmp := filepath.Join(os.TempDir(), "apa-x", "home")
	user, _ := os.UserHomeDir()
	for name, c := range map[string]struct {
		env  []string
		want string
	}{
		"run context":      {[]string{"APA_HOME=" + tmp, "APA_RUN_CONTEXT=/x/run_1"}, "APA_RUN_CONTEXT"},
		"run identity":     {[]string{"APA_HOME=" + tmp, "APA_RUN=run_1"}, "APA_RUN"},
		"run mark in PATH": {[]string{"APA_HOME=" + tmp, "PATH=/x/.apa-run"}, ".apa-run"},
		"no home":          {[]string{"APA_URL=http://127.0.0.1:18080"}, "APA_HOME"},
		"user home":        {[]string{"APA_HOME=" + filepath.Join(user, ".apa")}, "APA_HOME"},
		"live port":        {[]string{"APA_HOME=" + tmp, "APA_URL=http://127.0.0.1:7777"}, "7777"},
		"live localhost":   {[]string{"APA_HOME=" + tmp, "APA_URL=http://localhost:7777/v1"}, "7777"},
		"last value wins":  {[]string{"APA_HOME=" + tmp, "APA_HOME=" + filepath.Join(user, ".apa")}, "APA_HOME"},
	} {
		err := Check(c.env)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: 想要含 %q 的拒绝，得到 %v", name, c.want, err)
		}
	}
	if err := Check([]string{"APA_HOME=" + tmp, "APA_URL=http://127.0.0.1:54321", "PATH=/usr/bin"}); err != nil {
		t.Errorf("临时目录加空闲端口应通过: %v", err)
	}
}
