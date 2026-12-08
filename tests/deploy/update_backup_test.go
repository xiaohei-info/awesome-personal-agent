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
		// 重启前后 pid 不同（kickstart 之后换成新进程）；脚本据此确认新进程在跑，而不是还没退出的旧进程。
		"launchctl": "case \"$1\" in kickstart) : > '" + dir + "/kicked' ;; esac\n" +
			"if [ -e '" + dir + "/kicked' ]; then printf '%s\\n' '222 0 info.xiaohei.apa'; else printf '%s\\n' '111 0 info.xiaohei.apa'; fi\n",
		"codesign": "echo Identifier=stub >&2\n",
		"sleep":    "exit 0\n",
		// 重启后新的进程已打开账本（脚本用 lsof 确认写者就位）。
		"lsof": "printf '%s\\n' \"stub 222 stub 5u REG 1,1 1 1 $APA_HOME/ledger.db\"\n",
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
	// The Hermes conversation exporter comes with the plugin link, under the stable name its declaration uses.
	exporter := filepath.Join(dir, ".local", "bin", "hermes-apa-export")
	if got, _ := os.Readlink(exporter); got != filepath.Join(want, "export", "hermes-apa-export") {
		t.Errorf("hermes-apa-export -> %q", got)
	}
	if b, _ := os.ReadFile(filepath.Join(share, "links")); strings.TrimSpace(string(b)) != filepath.Join(hermes, "apa")+"\n"+exporter {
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

// restartingStubs 把替身换成"重启瞬间账本读不出来"：kickstart 之后（新进程已在跑，pid 换成 222）
// 只读查询以 SQLITE_CANTOPEN(14) 失败——账本没有活的写者时 WAL 索引不在位，那不是锁，busy 超时不会重试它。
// clearFlag 为真时，第一次等待之后账本就又可读（服务起来了）；为假时一直读不出来。
func restartingStubs(t *testing.T, dir string, clearFlag bool) (flag string) {
	t.Helper()
	flag = filepath.Join(dir, "restarting")
	kicked := filepath.Join(dir, "kicked")
	stubs := filepath.Join(dir, "stubs")
	write(t, filepath.Join(stubs, "launchctl"), "#!/bin/sh\ncase \"$1\" in kickstart) : > '"+flag+"'; : > '"+kicked+"' ;; esac\n"+
		"if [ -e '"+kicked+"' ]; then printf '%s\\n' '222 0 info.xiaohei.apa'; else printf '%s\\n' '111 0 info.xiaohei.apa'; fi\n", 0o755)
	write(t, filepath.Join(stubs, "sqlite3"), `#!/bin/sh
for a; do case "$a" in
.backup*) f=${a#.backup \'}; : > "${f%\'}"; echo 0; exit 0;;
*outcall_run*) echo 0; exit 0;;	# 重启前的"有在跑的任务"检查
esac; done
if [ -e '`+flag+`' ]; then
	echo "Parse error in 4th command line argument: unable to open database file (14)" >&2
	exit 1
fi
echo 7
`, 0o755)
	if clearFlag {
		write(t, filepath.Join(stubs, "sleep"), "#!/bin/sh\nrm -f '"+flag+"'\n", 0o755)
	}
	return flag
}

// 重启瞬间的 after 快照：旧脚本在 set -e 下被 sqlite3 的 SQLITE_CANTOPEN(14) 打断，pid、版本与回退命令都没打印。
// 现在先等服务就绪、读账本时重试，after.txt 照常写出，脚本以 0 退出。
func TestUpdateScriptRetriesTheAfterSnapshotWhileTheRestartSettles(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cmd := updateFixture(t, dir, "echo new\n")
	restartingStubs(t, dir, true)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("update.sh: %v\n%s", err, out)
	}
	for _, bad := range []string{"did not come up", "after snapshot failed"} {
		if strings.Contains(string(out), bad) {
			t.Errorf("readiness not waited for (%q):\n%s", bad, out)
		}
	}
	backups, _ := filepath.Glob(filepath.Join(home, "backup", "update-*"))
	if len(backups) != 1 {
		t.Fatalf("one backup expected: %v", backups)
	}
	if b, _ := os.ReadFile(filepath.Join(backups[0], "after.txt")); !strings.Contains(string(b), "max_seq 7") {
		t.Errorf("after.txt was not written after the retry: %q\n%s", b, out)
	}
	if b, _ := os.ReadFile(filepath.Join(backups[0], "ROLLBACK.txt")); !regexp.MustCompile(`^cp -p '.*/apa' .*launchctl kickstart -k gui/\$\(id -u\)/info\.xiaohei\.apa\n$`).MatchString(string(b)) {
		t.Errorf("ROLLBACK.txt: %q", b)
	}
}

// 服务起不来、账本一直读不出：仍要打印 pid、版本与回退命令（旧行为在这些之前就退出），并写 ROLLBACK.txt；
// 收尾后以非零退出码报告，让调用方知道这次部署没验成。
func TestUpdateScriptStillPrintsRollbackWhenTheAfterSnapshotFails(t *testing.T) {
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	cmd := updateFixture(t, dir, "echo new\n")
	restartingStubs(t, dir, false)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("a failed after snapshot must exit non-zero:\n%s", out)
	}
	for _, want := range []string{"pid 111 -> 222", "--- rollback\ncp -p ", "update finished with a problem"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	backups, _ := filepath.Glob(filepath.Join(home, "backup", "update-*"))
	if len(backups) != 1 {
		t.Fatalf("one backup expected: %v", backups)
	}
	rb, _ := os.ReadFile(filepath.Join(backups[0], "ROLLBACK.txt"))
	m := regexp.MustCompile(`(?m)^--- rollback\n(.+)$`).FindStringSubmatch(string(out))
	if m == nil || strings.TrimSpace(string(rb)) != m[1] {
		t.Errorf("ROLLBACK.txt %q is not the printed rollback command %v", rb, m)
	}
}
