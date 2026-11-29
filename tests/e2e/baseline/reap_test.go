//go:build e2e

package baseline

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const leakChildEnv = "APA_E2E_LEAK_CHILD"

// leftovers 报告 pid 的进程组是否还有进程、paths 里哪些还在。
func leftovers(pid int, paths []string) []string {
	var left []string
	if pid > 1 && syscall.Kill(-pid, 0) == nil {
		left = append(left, fmt.Sprintf("进程组 %d", pid))
	}
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			left = append(left, p)
		}
	}
	return left
}

// TestNoLeakAfterTest：用例正常结束后，它起的 apa serve 进程组与 APA_HOME、本地仓库目录都不在了。
func TestNoLeakAfterTest(t *testing.T) {
	var pid int
	var paths []string
	t.Run("env", func(t *testing.T) {
		e := New(t)
		e.StartKernel()
		pid, paths = e.ServePID(), []string{e.Root, strings.TrimPrefix(e.LocalRepo, "file://")}
	})
	if left := leftovers(pid, paths); len(left) > 0 {
		t.Fatalf("用例结束后有残留: %v", left)
	}
}

// TestLeakChild 只在 TestNoLeakOnAbort 拉起的子测试进程里运行：起一套环境，报出 pid 与目录后挂住，等父进程 kill -9。
func TestLeakChild(t *testing.T) {
	if os.Getenv(leakChildEnv) != "1" {
		t.Skip("只作 TestNoLeakOnAbort 的子进程运行")
	}
	e := New(t)
	e.StartKernel()
	fmt.Printf("LEAK %d %q %q %q\n", e.ServePID(), e.Root, strings.TrimPrefix(e.LocalRepo, "file://"), filepath.Dir(e.Bin["apa"]))
	time.Sleep(time.Hour)
}

// TestNoLeakOnAbort：测试进程被 kill -9（与 -timeout 超时、Ctrl-C 一样，t.Cleanup 和 TestMain 的 defer 都不运行）后，
// 它起的 apa serve 进程组、APA_HOME、本地仓库与二进制目录在数秒内被看管进程收掉。
func TestNoLeakOnAbort(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestLeakChild$", "-test.v")
	child.Env = append(os.Environ(), leakChildEnv+"=1")
	out, err := child.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var errb bytes.Buffer
	child.Stderr = &errb
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	lines := make(chan string, 1)
	go func() {
		defer close(lines)
		for sc := bufio.NewScanner(out); sc.Scan(); {
			if strings.HasPrefix(sc.Text(), "LEAK ") {
				lines <- sc.Text()
				return
			}
		}
	}()
	var line string
	select {
	case line = <-lines:
	case <-time.After(5 * time.Minute):
		t.Fatalf("子测试进程 5 分钟内没有起好环境: %s", errb.String())
	}
	var pid int
	var root, repo, bin string
	if _, err := fmt.Sscanf(line, "LEAK %d %q %q %q", &pid, &root, &repo, &bin); err != nil || pid <= 1 {
		t.Fatalf("子测试进程没有报出环境（%v）: %q %s", err, line, errb.String())
	}
	paths := []string{root, repo, bin}
	if left := leftovers(pid, paths); len(left) != len(paths)+1 {
		t.Fatalf("kill 之前环境就不全: 只有 %v", left)
	}
	t.Cleanup(func() { // 断言失败时也不把残留留给本机：按记录的进程组收掉
		if syscall.Kill(-pid, 0) == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	_ = child.Process.Kill()
	_ = child.Wait()
	deadline := time.Now().Add(20 * time.Second)
	for len(leftovers(pid, paths)) > 0 && time.Now().Before(deadline) {
		time.Sleep(100 * time.Millisecond)
	}
	if left := leftovers(pid, paths); len(left) > 0 {
		t.Fatalf("测试进程被 kill -9 后 20 秒仍有残留: %v", left)
	}
}

// procsRunning 列出命令行以 prefix 开头的进程 pid（按路径，不按名字）。
func procsRunning(t *testing.T, prefix string) []int {
	t.Helper()
	out, err := exec.Command("ps", "-axo", "pid=,command=").Output()
	if err != nil {
		t.Fatalf("ps: %v", err)
	}
	var pids []int
	for _, l := range strings.Split(string(out), "\n") {
		pid, cmd, _ := strings.Cut(strings.TrimSpace(l), " ")
		if n, err := strconv.Atoi(pid); err == nil && strings.HasPrefix(strings.TrimSpace(cmd), prefix) {
			pids = append(pids, n)
		}
	}
	return pids
}

// runBounded 限时运行 cmd，期间盯着命令行以 prefix 开头的进程数：超过 limit 或结束后仍有残留就全部杀掉并失败。
// 看管进程自成进程组，只杀 cmd 的组收不住递归，所以按 pid 逐个杀。
func runBounded(t *testing.T, cmd *exec.Cmd, prefix string, limit int) (string, int) {
	t.Helper()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { _ = cmd.Wait(); close(done) }()
	killAll := func(pids []int) {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		for _, p := range pids {
			_ = syscall.Kill(p, syscall.SIGKILL)
		}
		<-done
	}
	deadline := time.After(time.Minute)
	for {
		select {
		case <-done:
			time.Sleep(500 * time.Millisecond) // 若误拉起了看管子进程，给它露头的时间
			if pids := procsRunning(t, prefix); len(pids) > 0 {
				killAll(pids)
				t.Fatalf("测试进程退出后仍有 %d 个同一二进制的进程（拉起了子进程）:\n%s", len(pids), out.String())
			}
			return out.String(), cmd.ProcessState.ExitCode()
		case <-deadline:
			killAll(procsRunning(t, prefix))
			t.Fatalf("1 分钟没有结束（疑似递归）:\n%s", out.String())
		case <-time.After(100 * time.Millisecond):
			if pids := procsRunning(t, prefix); len(pids) > limit {
				killAll(pids)
				t.Fatalf("同一二进制的进程数到了 %d（递归拉起）:\n%s", len(pids), out.String())
			}
		}
	}
}

// TestMissingTestMainNoRecursion：缺 TestMain 的包调 New 只报错，不拉起看管进程，更不递归（11-29 事故）。
func TestMissingTestMainNoRecursion(t *testing.T) {
	exe := filepath.Join(t.TempDir(), "notestmain.test")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "go", "test", "-c", "-o", exe, "./testdata/notestmain").CombinedOutput(); err != nil {
		t.Fatalf("编译反例包: %v\n%s", err, out)
	}
	out, code := runBounded(t, exec.Command(exe, "-test.v"), exe, 1)
	if code == 0 || !strings.Contains(out, "缺 TestMain") {
		t.Fatalf("缺 TestMain 应失败并说明原因，退出码 %d:\n%s", code, out)
	}
}

// TestInheritedReaperMarkRefused：环境里继承了看管标记（值不是父进程 pid）时，测试二进制既不当看管、也不跑测试，直接失败。
func TestInheritedReaperMarkRefused(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=^TestNoLeakAfterTest$")
	cmd.Env = append(os.Environ(), reaperEnv+"=1")
	out, code := runBounded(t, cmd, os.Args[0]+" -test.run=^TestNoLeakAfterTest$", 1)
	if code != 2 || !strings.Contains(out, "拒绝运行") {
		t.Fatalf("继承的看管标记应以退出码 2 拒绝，得 %d:\n%s", code, out)
	}
}
