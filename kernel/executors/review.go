package executors

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/eventlog"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// 声明命令的警示类别码（§14.12）：本人确认前要看清它要跑的程序。Web 按词表渲染。
const (
	WarnCommandMissing = "command_missing" // 程序在本机不存在或不可执行
	WarnCommandTemp    = "command_temp"    // 程序在临时目录里，重启或清理后就没了
	WarnCommandTest    = "command_test"    // 程序像测试桩（测试构建目录或名字带 stub）
)

// Listed 是查看声明时的一行：声明本身，加上是谁提交或登记的（该版本 executor.declared / executor.confirmed 事件的操作者）
// 与命令的警示。只用于读，不进事件载荷。
type Listed struct {
	Record
	DeclaredBy *domain.Actor `json:"declared_by,omitempty"`
	Warnings   []string      `json:"warnings,omitempty"`
}

func reviewed(tx *store.Tx, recs []Record) ([]Listed, error) {
	out := make([]Listed, 0, len(recs))
	by := map[string]map[int64]domain.Actor{}
	for _, r := range recs {
		if _, ok := by[r.Harness]; !ok {
			m, err := declarers(tx, r.Harness)
			if err != nil {
				return nil, err
			}
			by[r.Harness] = m
		}
		l := Listed{Record: r, Warnings: CommandWarnings(r.Declaration)}
		if a, ok := by[r.Harness][r.Rev]; ok {
			l.DeclaredBy = &a
		}
		out = append(out, l)
	}
	return out, nil
}

// declarers 按版本给出提交者：插件提交的版本取 executor.declared 的操作者；本人直接登记的版本没有提交事件，取 executor.confirmed 的。
func declarers(tx *store.Tx, harness string) (map[int64]domain.Actor, error) {
	evs, err := eventlog.ReadObject(tx, "executors:declaration:"+harness)
	if err != nil {
		return nil, err
	}
	m := map[int64]domain.Actor{}
	for _, e := range evs {
		if e.Event.Type != EvDeclared && e.Event.Type != EvConfirmed {
			continue
		}
		var p struct {
			Rev int64 `json:"rev"`
		}
		if json.Unmarshal(e.Event.Payload, &p) != nil {
			continue
		}
		if _, seen := m[p.Rev]; e.Event.Type == EvDeclared || !seen {
			m[p.Rev] = e.Event.Actor
		}
	}
	return m, nil
}

// CommandWarnings 检查声明的无头运行程序（command 的第一段；resume 只是追加的参数）；没有 headless 时没有警示。
func CommandWarnings(d Declaration) []string {
	if d.Headless == nil || len(d.Headless.Command) == 0 {
		return nil
	}
	p := d.Headless.Command[0]
	var out []string
	if !ProgramExists(p) {
		out = append(out, WarnCommandMissing)
	}
	if inTempDir(p) {
		out = append(out, WarnCommandTemp)
	}
	if strings.Contains(strings.ToLower(filepath.Base(p)), "stub") || strings.Contains(p, "apa-e2e") {
		out = append(out, WarnCommandTest)
	}
	return out
}

// ProgramExists 判断程序是否存在且可执行：含 / 的当路径，否则在 PATH 里找（内核不拉起进程，只看文件）。
func ProgramExists(prog string) bool {
	ok := func(p string) bool {
		st, err := os.Stat(p)
		return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
	}
	if prog == "" {
		return false
	}
	if strings.ContainsRune(prog, '/') {
		return ok(prog)
	}
	for _, d := range filepath.SplitList(os.Getenv("PATH")) {
		if d == "" {
			d = "."
		}
		if ok(filepath.Join(d, prog)) {
			return true
		}
	}
	return false
}

// inTempDir：系统临时目录（含 macOS 每用户的 /var/folders）下的程序，重启或清理后就没了。
func inTempDir(p string) bool {
	if !filepath.IsAbs(p) {
		return false
	}
	p = filepath.Clean(p)
	for _, r := range []string{os.TempDir(), "/tmp", "/private/tmp", "/var/folders", "/private/var/folders"} {
		r = filepath.Clean(r)
		if p == r || strings.HasPrefix(p, r+string(filepath.Separator)) {
			return true
		}
	}
	return false
}
