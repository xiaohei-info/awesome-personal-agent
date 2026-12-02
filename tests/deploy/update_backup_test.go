package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 回滚缺料的回归：旧二进制严格解码声明，读不了新版本加了字段的声明文件；只换回二进制会拒绝启动。
// update.sh 须把旧 hosted-reader 与主机声明目录一起备份，打印的回退命令把三样一起换回。
// launchctl、codesign、sqlite3、sleep 用替身（只在 macOS 上有或会拖慢测试），脚本本身原样执行。
func write(t *testing.T, p, body string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), mode); err != nil {
		t.Fatal(err)
	}
}

// updateFixture 在 dir 下摆好替身、数据目录、旧安装与新二进制（newApa 是新 apa 的脚本体），返回运行 update.sh 的命令。
func updateFixture(t *testing.T, dir, newApa string) *exec.Cmd {
	t.Helper()
	stubs, home, bin, newDir := filepath.Join(dir, "stubs"), filepath.Join(dir, "home"), filepath.Join(dir, "bin"), filepath.Join(dir, "new")
	for name, body := range map[string]string{
		"launchctl": "exit 0\n",
		"codesign":  "echo Identifier=stub >&2\n",
		"sleep":     "exit 0\n",
		// .backup 写出目标文件；查询一律答 0（没有在跑的运行）。
		"sqlite3": `for a; do case "$a" in .backup*) f=${a#.backup \'}; : > "${f%\'}";; esac; done; echo 0` + "\n",
	} {
		write(t, filepath.Join(stubs, name), "#!/bin/sh\n"+body, 0o755)
	}
	write(t, filepath.Join(home, "ledger.db"), "", 0o600)
	write(t, filepath.Join(home, "declarations", "paseo.json"), `{"harness":"paseo","v":"old"}`, 0o600)
	write(t, filepath.Join(bin, "apa"), "#!/bin/sh\necho old\n", 0o755)
	write(t, filepath.Join(bin, "hosted-reader"), "#!/bin/sh\necho old-reader\n", 0o755)
	write(t, filepath.Join(newDir, "apa"), "#!/bin/sh\n"+newApa, 0o755)
	write(t, filepath.Join(newDir, "hosted-reader"), "#!/bin/sh\necho new-reader\n", 0o755)

	cmd := exec.Command("sh", root+"launchd/update.sh", filepath.Join(newDir, "apa"))
	cmd.Env = append(os.Environ(), "PATH="+stubs+":"+os.Getenv("PATH"), "HOME="+dir, "APA_HOME="+home, "APA_INSTALL="+filepath.Join(bin, "apa"))
	return cmd
}

func TestUpdateScriptBacksUpAndRollsBackDeclarationsAndReader(t *testing.T) {
	dir := t.TempDir()
	home, bin := filepath.Join(dir, "home"), filepath.Join(dir, "bin")
	cmd := updateFixture(t, dir, "echo new\n")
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
	write(t, filepath.Join(home, "declarations", "paseo.json"), `{"harness":"paseo","v":"new"}`, 0o600)
	write(t, filepath.Join(home, "declarations", "extra.json"), `{}`, 0o600)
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

// 宿主插件随二进制按版本安装：拷到 <安装目录>/../share/apa/plugins/<版本>-<短 commit>/，只切换已有的链接（没装的不新建；旧的七个 apa-* 链接并成一个 apa），
// 记下切过的链接，只留最近 3 份，并提示重启宿主进程。
func TestUpdateScriptInstallsPluginsPerVersionAndSwitchesExistingLinks(t *testing.T) {
	dir := t.TempDir()
	hermes := filepath.Join(dir, ".hermes", "plugins")
	share := filepath.Join(dir, "share", "apa", "plugins")
	if err := os.MkdirAll(hermes, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/somewhere/checkout/plugins/hermes/tools", filepath.Join(hermes, "apa-tools")); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour)
	for i, v := range []string{"0.1.0-aaaaaaa", "0.1.1-bbbbbbb", "0.1.2-ccccccc"} {
		write(t, filepath.Join(share, v, "hermes", "install.sh"), "", 0o644)
		at := old.Add(time.Duration(i) * time.Minute)
		if err := os.Chtimes(filepath.Join(share, v), at, at); err != nil {
			t.Fatal(err)
		}
	}
	cmd := updateFixture(t, dir, `[ "$1" = version ] && echo '{"version":"0.2.0","commit":"abcdef1234567890","test_clock":false}'`+"\n")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("update.sh: %v\n%s", err, out)
	}
	real, _ := filepath.EvalSymlinks(share)
	want := filepath.Join(real, "0.2.0-abcdef1", "hermes")
	if got, _ := os.Readlink(filepath.Join(hermes, "apa")); got != want {
		t.Errorf("apa -> %q, want %q\n%s", got, want, out)
	}
	for _, old := range []string{"apa-tools", "apa-core"} {
		if _, err := os.Lstat(filepath.Join(hermes, old)); err == nil {
			t.Errorf("%s: the old link stays, or was created", old)
		}
	}
	if _, err := os.Stat(filepath.Join(want, "plugin.yaml")); err != nil {
		t.Errorf("plugins not copied: %v", err)
	}
	if b, _ := os.ReadFile(filepath.Join(share, "links")); strings.TrimSpace(string(b)) != filepath.Join(hermes, "apa") {
		t.Errorf("links file: %q", b)
	}
	ents, _ := os.ReadDir(share)
	var kept []string
	for _, e := range ents {
		if e.IsDir() {
			kept = append(kept, e.Name())
		}
	}
	if strings.Join(kept, " ") != "0.1.1-bbbbbbb 0.1.2-ccccccc 0.2.0-abcdef1" {
		t.Errorf("kept installs: %v", kept)
	}
	if !strings.Contains(string(out), "restart") {
		t.Errorf("no restart hint:\n%s", out)
	}
}
