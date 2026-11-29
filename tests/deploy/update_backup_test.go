package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 回滚缺料的回归：旧二进制严格解码声明，读不了新版本加了字段的声明文件；只换回二进制会拒绝启动。
// update.sh 须把旧 hosted-reader 与主机声明目录一起备份，打印的回退命令把三样一起换回。
// launchctl、codesign、sqlite3、sleep 用替身（只在 macOS 上有或会拖慢测试），脚本本身原样执行。
func TestUpdateScriptBacksUpAndRollsBackDeclarationsAndReader(t *testing.T) {
	dir := t.TempDir()
	stubs, home, bin, newDir := filepath.Join(dir, "stubs"), filepath.Join(dir, "home"), filepath.Join(dir, "bin"), filepath.Join(dir, "new")
	write := func(p, body string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
	}
	for name, body := range map[string]string{
		"launchctl": "exit 0\n",
		"codesign":  "echo Identifier=stub >&2\n",
		"sleep":     "exit 0\n",
		// .backup 写出目标文件；查询一律答 0（没有在跑的运行）。
		"sqlite3": `for a; do case "$a" in .backup*) f=${a#.backup \'}; : > "${f%\'}";; esac; done; echo 0` + "\n",
	} {
		write(filepath.Join(stubs, name), "#!/bin/sh\n"+body, 0o755)
	}
	write(filepath.Join(home, "ledger.db"), "", 0o600)
	write(filepath.Join(home, "declarations", "paseo.json"), `{"harness":"paseo","v":"old"}`, 0o600)
	write(filepath.Join(bin, "apa"), "#!/bin/sh\necho old\n", 0o755)
	write(filepath.Join(bin, "hosted-reader"), "#!/bin/sh\necho old-reader\n", 0o755)
	write(filepath.Join(newDir, "apa"), "#!/bin/sh\necho new\n", 0o755)
	write(filepath.Join(newDir, "hosted-reader"), "#!/bin/sh\necho new-reader\n", 0o755)

	cmd := exec.Command("sh", root+"launchd/update.sh", filepath.Join(newDir, "apa"))
	cmd.Env = append(os.Environ(), "PATH="+stubs+":"+os.Getenv("PATH"), "HOME="+dir, "APA_HOME="+home, "APA_INSTALL="+filepath.Join(bin, "apa"))
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("update.sh: %v\n%s", err, out)
	}
	backups, _ := filepath.Glob(filepath.Join(home, "backup", "update-*"))
	if len(backups) != 1 {
		t.Fatalf("one backup expected: %v", backups)
	}
	for _, f := range []string{"apa", "hosted-reader", "declarations/paseo.json"} {
		if _, err := os.Stat(filepath.Join(backups[0], f)); err != nil {
			t.Errorf("the backup lacks %s: %v", f, err)
		}
	}
	// 上线后声明目录换成新版本（带新字段），再按打印的回退命令换回。
	write(filepath.Join(home, "declarations", "paseo.json"), `{"harness":"paseo","v":"new"}`, 0o600)
	write(filepath.Join(home, "declarations", "extra.json"), `{}`, 0o600)
	m := regexp.MustCompile(`(?m)^--- rollback\n(.+)$`).FindStringSubmatch(string(out))
	if m == nil {
		t.Fatalf("no rollback command:\n%s", out)
	}
	rb := exec.Command("sh", "-c", m[1])
	rb.Env = cmd.Env
	if o, err := rb.CombinedOutput(); err != nil {
		t.Fatalf("rollback %q: %v\n%s", m[1], err, o)
	}
	for f, want := range map[string]string{"apa": "old", "hosted-reader": "old-reader"} {
		if b, _ := os.ReadFile(filepath.Join(bin, f)); !strings.Contains(string(b), "echo "+want+"\n") {
			t.Errorf("%s not rolled back: %s", f, b)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(home, "declarations", "paseo.json")); !strings.Contains(string(b), `"old"`) {
		t.Errorf("declarations not rolled back: %s", b)
	}
	if _, err := os.Stat(filepath.Join(home, "declarations", "extra.json")); err == nil {
		t.Error("a declaration added after the update survives the rollback")
	}
}
