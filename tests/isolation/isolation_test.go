package isolation

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Inherited APA_* variables are dropped, test switches stay, APA_HOME becomes a temporary directory.
func TestScrubDropsInheritedEnv(t *testing.T) {
	t.Setenv("APA_AGENT", "hermes")
	t.Setenv("APA_URL", "http://127.0.0.1:7777")
	user, _ := os.UserHomeDir()
	t.Setenv("APA_HOME", filepath.Join(user, ".apa"))
	t.Setenv("APA_E2E_TEST_REPO", "file:///repo")
	t.Setenv("APA_V01_BIN", "/bin/old")
	home, err := Scrub()
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(home)
	for _, k := range []string{"APA_AGENT", "APA_URL"} {
		if v, ok := os.LookupEnv(k); ok {
			t.Errorf("%s 没清掉: %q", k, v)
		}
	}
	if os.Getenv("APA_E2E_TEST_REPO") == "" || os.Getenv("APA_V01_BIN") == "" {
		t.Error("测试开关被清掉了")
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
		"no home":         {[]string{"PATH=/usr/bin"}, "APA_HOME"},
		"user home":       {[]string{"APA_HOME=" + filepath.Join(user, ".apa")}, "APA_HOME"},
		"retired url":     {[]string{"APA_HOME=" + tmp, "APA_URL=http://127.0.0.1:54321"}, "APA_URL"},
		"retired token":   {[]string{"APA_HOME=" + tmp, "APA_TOKEN=x"}, "APA_TOKEN"},
		"last value wins": {[]string{"APA_HOME=" + tmp, "APA_HOME=" + filepath.Join(user, ".apa")}, "APA_HOME"},
	} {
		err := Check(c.env)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: 想要含 %q 的拒绝，得到 %v", name, c.want, err)
		}
	}
	if err := Check([]string{"APA_HOME=" + tmp, "PATH=/usr/bin"}); err != nil {
		t.Errorf("临时目录应通过: %v", err)
	}
}

// As writes a 0600 key file under a temporary home and returns the --as flags; a real home is refused.
func TestAsWritesAKeyUnderTheTemporaryHome(t *testing.T) {
	home := t.TempDir()
	args, err := As(home, "http://127.0.0.1:54321", "tok")
	if err != nil || len(args) != 2 || args[0] != "--as" {
		t.Fatalf("As: %v %v", args, err)
	}
	p := filepath.Join(home, "keys", args[1]+".json")
	st, err := os.Stat(p)
	if err != nil || st.Mode().Perm() != 0o600 {
		t.Fatalf("key file %s: %v %v", p, st, err)
	}
	b, _ := os.ReadFile(p)
	var k struct{ URL, Token string }
	if json.Unmarshal(b, &k) != nil || k.URL != "http://127.0.0.1:54321" || k.Token != "tok" {
		t.Fatalf("key = %s", b)
	}
	if again, _ := As(home, "http://127.0.0.1:54321", "tok"); again[1] != args[1] {
		t.Fatalf("same token, different name: %v %v", args, again)
	}
	user, _ := os.UserHomeDir()
	if _, err := As(filepath.Join(user, ".apa"), "http://x", "t"); err == nil {
		t.Fatal("a real APA_HOME must be refused")
	}
}
