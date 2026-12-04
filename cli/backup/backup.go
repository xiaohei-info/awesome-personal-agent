// Package backup 实现主机本地的 `apa backup create|verify|restore` 与升级前自动快照（设计 §16.5，附录 B.1）。
// 备份是一个 0700 目录：账本用在线备份导出的单文件副本，加配置与数据文件，外带 manifest.json
// （APA 版本、各模块数据结构版本、各表行数、文件哈希）。回退只有"旧二进制 + 升级前快照 + restore"一条路，不提供逆向迁移。
package backup

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/secrets"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/store"
)

// ManifestFile 是备份目录里的清单文件名；它描述备份，不属于数据目录，恢复时不落入目标。
const ManifestFile = "manifest.json"

const manifestFormat = 1

// 备份范围（§16.5）：不含 runs/、run-credentials/、logs/、backups/。
var (
	plainFiles = []string{"config.yaml", "sources.json"}
	plainDirs  = []string{"blobs", "packs", "declarations"}
	secretDirs = []string{"sources", "webhook-keys"} // 来源凭据与接收密钥明文；--no-secrets 不含
	// 连接凭据的主密钥（§5.5）：密文本来就在账本里，带上它恢复后连接照常可用；--no-secrets 不含，恢复后连接显示要重填。
	secretFiles = []string{secrets.KeyFile}
)

// Manifest 是 manifest.json。
type Manifest struct {
	Format     int    `json:"format"`
	APAVersion string `json:"apa_version"`
	CreatedAt  string `json:"created_at"`
	NoSecrets  bool   `json:"no_secrets"`
	Schema     struct {
		Ledger  int            `json:"ledger"`
		Modules map[string]int `json:"modules"`
	} `json:"schema"`
	Tables      map[string]int64  `json:"tables"`
	EventMaxSeq int64             `json:"event_max_seq"`
	Files       map[string]string `json:"files"`              // 相对路径 → sha256
	Dirs        []string          `json:"dirs"`               // 含空目录，恢复时原样建出
	Withheld    []string          `json:"withheld,omitempty"` // --no-secrets 时没进备份的密钥条目（sources/<id>、webhook-keys/<id>），只记名字，不记内容

	Dir string `json:"-"` // 备份目录（Create 返回时填）
	// Pruned are older backups removed from <home>/backups after this one was written (KeepBackups).
	Pruned   []string `json:"-"`
	PruneErr error    `json:"-"`
}

// KeepBackups is how many backups are kept in <home>/backups (backups made with `apa backup create` without --out
// and pre-upgrade snapshots, newest first by creation time). Backups written elsewhere are not counted or touched.
const KeepBackups = 5

// Options 是 Create 的参数。
type Options struct {
	Out       string // 为空时用 <home>/backups/backup-<时刻>
	NoSecrets bool
	core      bool // 升级前快照：只含账本与配置
}

func conflict(why, next string) error { return domain.NewError(domain.CodeConflict, why, next) }
func usage(why, next string) error    { return domain.NewError(domain.CodeInvalidRequest, why, next) }

func apaVersion() string {
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		return bi.Main.Version
	}
	return "devel"
}

// emptyTarget 确认 dir 不存在或是空目录；否则返回冲突错误。
func emptyTarget(dir string) error {
	fi, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return conflict("the target is not a directory: "+dir, "give a new or empty directory")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	if len(ents) > 0 {
		return conflict("the target directory is not empty: "+dir+"; backups are only written or restored to an empty directory", "give a new or empty directory; an APA home in use is never overwritten")
	}
	return nil
}

// Create 导出 home 的备份。服务运行中也可执行：账本经在线备份取一致快照，不迁移、不改源账本。
func Create(ctx context.Context, home string, o Options, reg *store.Registry, now time.Time) (m Manifest, err error) {
	l := config.LayoutOf(home)
	if _, err := os.Stat(l.Ledger); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return m, domain.NewError(domain.CodeNotFound, "no ledger in "+home, "set APA_HOME to the data directory to back up")
		}
		return m, err
	}
	out := o.Out
	if out == "" {
		out = filepath.Join(l.Home, "backups", "backup-"+now.UTC().Format("20060102T150405Z"))
	}
	if out, err = filepath.Abs(out); err != nil {
		return m, err
	}
	if err := emptyTarget(out); err != nil {
		return m, err
	}
	_, statErr := os.Lstat(out) // 目标是否原本就在（空目录）
	if err := os.MkdirAll(out, 0o700); err != nil {
		return m, err
	}
	defer func() {
		if err != nil { // 失败不留半个备份（含明文密钥）
			if statErr == nil { // 原本就在：只清内容，保留目录本身
				clearDir(out)
			} else {
				os.RemoveAll(out)
			}
		}
	}()
	if err := os.Chmod(out, 0o700); err != nil {
		return m, err
	}
	ledger := filepath.Join(out, store.LedgerFile)
	if err := store.BackupFile(ctx, home, ledger); err != nil {
		return m, err
	}
	if err := os.Chmod(ledger, 0o600); err != nil {
		return m, err
	}
	files, dirs := plainFiles, plainDirs
	if o.core {
		files, dirs = []string{"config.yaml"}, nil
	} else if !o.NoSecrets {
		dirs = append(append([]string{}, dirs...), secretDirs...)
		files = append(append([]string{}, files...), secretFiles...)
	}
	for _, f := range files {
		if err := copyFile(filepath.Join(home, f), filepath.Join(out, f)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return m, err
		}
		if f == secrets.KeyFile {
			if err := os.Chmod(filepath.Join(out, f), 0o600); err != nil && !errors.Is(err, os.ErrNotExist) {
				return m, err
			}
		}
	}
	for _, d := range dirs {
		if err := copyTree(filepath.Join(home, d), filepath.Join(out, d)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return m, err
		}
	}
	info, err := store.Inspect(ledger, reg)
	if err != nil {
		return m, err
	}
	var withheld []string
	if o.NoSecrets && !o.core {
		withheld = secretEntries(home)
	}
	m = Manifest{Withheld: withheld, Format: manifestFormat, APAVersion: apaVersion(), CreatedAt: now.UTC().Format(time.RFC3339), NoSecrets: o.NoSecrets,
		Tables: info.Tables, EventMaxSeq: info.EventMaxSeq, Dir: out}
	m.Schema.Ledger, m.Schema.Modules = info.Ledger, info.Modules
	if m.Files, m.Dirs, err = scan(out); err != nil {
		return m, err
	}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return m, err
	}
	if err := os.WriteFile(filepath.Join(out, ManifestFile), append(b, '\n'), 0o600); err != nil {
		return m, err
	}
	// The backup is complete here: failing to prune older ones is reported with it, never undoes it.
	if dir := filepath.Join(l.Home, "backups"); filepath.Dir(out) == dir {
		m.Pruned, m.PruneErr = prune(dir, out, KeepBackups)
	}
	return m, nil
}

// prune removes the backups in dir beyond the newest keep, never the one just written (current). Only directories
// with a readable manifest count as backups; anything else in dir is left alone.
func prune(dir, current string, keep int) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	type bk struct{ dir, at string }
	var all []bk
	for _, e := range ents {
		p := filepath.Join(dir, e.Name())
		if !e.IsDir() || p == current {
			continue
		}
		if m, err := readManifest(p); err == nil {
			all = append(all, bk{p, m.CreatedAt})
		}
	}
	// RFC 3339 in UTC sorts as text; the name breaks ties within a second.
	slices.SortFunc(all, func(a, b bk) int { return cmp.Or(cmp.Compare(b.at, a.at), cmp.Compare(b.dir, a.dir)) })
	var out []string
	for i, b := range all {
		if i < keep-1 { // the current backup is the newest one kept
			continue
		}
		if err := os.RemoveAll(b.dir); err != nil {
			return out, err
		}
		out = append(out, b.dir)
	}
	return out, nil
}

// secretEntries 列出 home 里每个来源的凭据目录与接收密钥文件（只取名字），--no-secrets 恢复后据此提示补齐。
func secretEntries(home string) (out []string) {
	for _, d := range secretDirs {
		ents, _ := os.ReadDir(filepath.Join(home, d))
		for _, e := range ents {
			out = append(out, d+"/"+e.Name())
		}
	}
	for _, f := range secretFiles {
		if _, err := os.Stat(filepath.Join(home, f)); err == nil {
			out = append(out, f)
		}
	}
	return out
}

func clearDir(dir string) {
	ents, _ := os.ReadDir(dir)
	for _, e := range ents {
		os.RemoveAll(filepath.Join(dir, e.Name()))
	}
}

// scan 返回目录下除清单外的全部文件哈希与全部子目录。遇到符号链接等非常规文件即报错：备份只含普通文件。
func scan(root string) (files map[string]string, dirs []string, err error) {
	files = map[string]string{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case rel == ".":
		case d.IsDir():
			dirs = append(dirs, filepath.ToSlash(rel))
		case !d.Type().IsRegular():
			return fmt.Errorf("backup: %s is not a regular file", rel)
		case rel != ManifestFile:
			h, err := hashFile(p)
			if err != nil {
				return err
			}
			files[filepath.ToSlash(rel)] = h
		}
		return nil
	})
	sort.Strings(dirs)
	return
}

func hashFile(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	fi, err := in.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("backup: %s is not a regular file", src)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return writeFrom(in, dst, fi.Mode().Perm())
}

func writeFrom(in io.Reader, dst string, perm os.FileMode) error {
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Chmod(dst, perm) // 不受 umask 影响
}

func copyTree(src, dst string) error {
	if _, err := os.Stat(src); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, werr error) error {
		if werr != nil {
			return werr
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		return copyFile(p, filepath.Join(dst, rel))
	})
}

// Report 是 Verify 通过时的结果。
type Report struct {
	Manifest         Manifest
	Files            int
	HashesOK         bool
	IntegrityOK      bool
	EventsContinuous bool
	EventMaxSeq      int64
}

func readManifest(dir string) (Manifest, error) {
	var m Manifest
	b, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return m, domain.NewError(domain.CodeInternal, "backup manifest unreadable: "+err.Error(), "point at a directory made by `apa backup create`")
	}
	if err := json.Unmarshal(b, &m); err != nil || m.Format != manifestFormat || m.Files == nil {
		return m, domain.NewError(domain.CodeInternal, "backup manifest is malformed or from an unknown format", "the backup cannot be used; make a new one")
	}
	for rel := range m.Files {
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return m, domain.NewError(domain.CodeInternal, "backup manifest lists a path outside the backup: "+rel, "the backup cannot be used; make a new one")
		}
	}
	m.Dir = dir
	return m, nil
}

// Verify 核对清单里的文件哈希（含多出与缺少的文件），对账本副本做完整性检查，并检查 Event 序号连续。
// 任一项不过都列在错误里（退出码 1）。账本里有 reg 不认识的迁移同样不过。
func Verify(dir string, reg *store.Registry) (Report, error) {
	dir, err := filepath.Abs(dir) // 相对路径也要能进 sqlite 的 file: URI
	if err != nil {
		return Report{}, err
	}
	m, err := readManifest(dir)
	if err != nil {
		return Report{}, err
	}
	var problems []string
	files, _, err := scan(dir)
	if err != nil {
		problems = append(problems, err.Error())
	}
	hashesOK := true
	for rel, want := range m.Files {
		got, ok := files[rel]
		switch {
		case !ok:
			problems = append(problems, "missing file: "+rel)
		case got != want:
			problems = append(problems, "hash mismatch: "+rel)
		default:
			continue
		}
		hashesOK = false
	}
	for rel := range files {
		if _, ok := m.Files[rel]; !ok {
			problems = append(problems, "unlisted file: "+rel)
			hashesOK = false
		}
	}
	rep := Report{Manifest: m, Files: len(m.Files), HashesOK: hashesOK}
	if _, ok := m.Files[store.LedgerFile]; !ok {
		problems = append(problems, "manifest lists no ledger")
	} else if info, err := store.Inspect(filepath.Join(dir, store.LedgerFile), reg); err != nil {
		problems = append(problems, "ledger: "+err.Error())
	} else {
		rep.IntegrityOK, rep.EventMaxSeq, rep.EventsContinuous = true, info.EventMaxSeq, info.EventContinuous
		if !info.EventContinuous {
			problems = append(problems, "event sequence is not continuous")
		}
		if info.Ledger != m.Schema.Ledger || info.EventMaxSeq != m.EventMaxSeq || !sameTables(info.Tables, m.Tables) {
			problems = append(problems, "manifest does not match the ledger copy")
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return rep, domain.NewError(domain.CodeInternal, "backup verification failed: "+strings.Join(problems, "; "), "do not restore from this backup; make a new one")
	}
	return rep, nil
}

func sameTables(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// Result 是 Restore 的结果。
type Result struct {
	Home         string
	SchemaLedger int
	NoSecrets    bool
	Notices      []string
}

// Restore 把备份恢复到空目录 target（不存在则新建）。目标非空、备份校验不过、
// 备份的账本结构版本高于当前二进制时一律拒绝，且不在目标留下任何文件。
func Restore(dir, target string, reg *store.Registry) (res Result, err error) {
	if dir, err = filepath.Abs(dir); err != nil {
		return Result{}, err
	}
	m, err := readManifest(dir)
	if err != nil {
		return Result{}, err
	}
	if m.Schema.Ledger > reg.SchemaLedger() {
		return Result{}, usage(fmt.Sprintf("the backup's ledger structure version %d is newer than this binary's %d", m.Schema.Ledger, reg.SchemaLedger()),
			"restore it with the newer APA binary that made it")
	}
	if _, err := Verify(dir, reg); err != nil {
		return Result{}, err
	}
	if target, err = filepath.Abs(target); err != nil {
		return Result{}, err
	}
	if err := emptyTarget(target); err != nil {
		return Result{}, err
	}
	_, statErr := os.Lstat(target) // 目标是否原本就在（空目录）
	defer func() {
		if err != nil {
			if statErr == nil { // 原本就在：只清内容，保留目录本身
				clearDir(target)
			} else {
				os.RemoveAll(target)
			}
		}
	}()
	if err = os.MkdirAll(target, 0o755); err != nil {
		return Result{}, err
	}
	for _, d := range m.Dirs {
		if err = os.MkdirAll(filepath.Join(target, filepath.FromSlash(d)), 0o755); err != nil {
			return Result{}, err
		}
	}
	for rel := range m.Files {
		perm := os.FileMode(0o644)
		if top, _, _ := strings.Cut(rel, "/"); top == "sources" || top == "webhook-keys" || rel == store.LedgerFile || rel == secrets.KeyFile {
			perm = 0o600
		}
		dst := filepath.Join(target, filepath.FromSlash(rel))
		in, oerr := os.Open(filepath.Join(dir, filepath.FromSlash(rel)))
		if oerr != nil {
			return Result{}, oerr
		}
		err = writeFrom(in, dst, perm)
		in.Close()
		if err != nil {
			return Result{}, err
		}
	}
	if err = config.LayoutOf(target).Ensure(); err != nil { // 补齐没进备份的目录（runs/、logs/ 等；密钥目录 0700）
		return Result{}, err
	}
	pending, err := rebaseSources(target)
	if err != nil {
		return Result{}, err
	}
	res = Result{Home: target, SchemaLedger: m.Schema.Ledger, NoSecrets: m.NoSecrets}
	if m.NoSecrets {
		if err = writeNotice(target, append(m.Withheld, pending...)); err != nil {
			return Result{}, err
		}
		res.Notices = []string{
			"this backup holds no source credentials: re-authenticate every source (`apa source auth <id>` or the tool's own login)",
			"this backup holds no webhook receive keys: rotate each webhook source's key; the old keys are rejected",
		}
	}
	return res, nil
}

// PreUpgradeSnapshot 在账本有待办迁移时，于 <home>/backups/ 下留一份只含账本与配置的升级前快照并返回其目录；
// 没有账本或没有待办迁移时返回空串。快照失败则返回错误，调用方不得继续迁移。
func PreUpgradeSnapshot(ctx context.Context, home string, reg *store.Registry, now time.Time) (string, error) {
	pending, err := store.Pending(home, reg)
	if err != nil || !pending {
		return "", err
	}
	base := filepath.Join(home, "backups", "pre-upgrade-"+now.UTC().Format("20060102T150405Z"))
	out := base
	for n := 2; ; n++ { // 同一秒再次启动不覆盖前一份
		if _, err := os.Lstat(out); err != nil { // 不存在（或父路径不可用，留给 Create 报错）
			break
		}
		out = fmt.Sprintf("%s-%d", base, n)
	}
	m, err := Create(ctx, home, Options{Out: out, core: true}, reg, now)
	if err != nil {
		return "", fmt.Errorf("pre-upgrade snapshot failed, the ledger was not migrated: %w", err)
	}
	return m.Dir, nil
}

// NoticeFile 是 --no-secrets 恢复后留在数据目录里的待办记录；apa doctor 据此持续提示，直到凭据与接收密钥补齐。
const NoticeFile = "restore-notice.json"

// Notice 是 NoticeFile 的内容：Withheld 是备份时没带的密钥条目（sources/<id>、webhook-keys/<id>）。
type Notice struct {
	NoSecrets bool     `json:"no_secrets"`
	Withheld  []string `json:"withheld"`
}

func writeNotice(home string, withheld []string) error {
	seen := map[string]bool{}
	n := Notice{NoSecrets: true, Withheld: []string{}}
	for _, w := range withheld {
		if !seen[w] {
			seen[w] = true
			n.Withheld = append(n.Withheld, w)
		}
	}
	sort.Strings(n.Withheld)
	b, err := json.MarshalIndent(n, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(home, NoticeFile), append(b, '\n'), 0o600)
}

// ReadNotice 读 home 里的待办记录；没有（不是 --no-secrets 恢复出来的）返回 false。
func ReadNotice(home string) (n Notice, ok bool) {
	b, err := os.ReadFile(filepath.Join(home, NoticeFile))
	return n, err == nil && json.Unmarshal(b, &n) == nil && n.NoSecrets
}

// rebaseSources 把恢复出的 sources.json 里指向旧数据目录的 credentials_path 改到新目录的 sources/<id>/ 下
// （registry 要求凭据路径在来源自己的目录里），并返回带 credentials_path 的来源对应的 sources/<id>。
// 文件缺失或不是预期形状就原样不动：那是 apa serve 与 doctor 本来就会报的问题。
// shortcut: 靠路径里最后一个 /sources/<id> 段认旧目录，不在清单里记旧 home；凭据不在 <旧 home>/sources/<id>/ 下的登记本来就非法，原样保留。
func rebaseSources(home string) (pending []string, err error) {
	path := config.LayoutOf(home).HostSources
	b, rerr := os.ReadFile(path)
	if rerr != nil {
		return nil, nil
	}
	var top map[string]json.RawMessage
	var list []map[string]json.RawMessage
	if json.Unmarshal(b, &top) != nil || json.Unmarshal(top["sources"], &list) != nil {
		return nil, nil
	}
	changed := false
	for _, s := range list {
		var id, cp string
		if json.Unmarshal(s["id"], &id) != nil || json.Unmarshal(s["credentials_path"], &cp) != nil || id == "" || cp == "" {
			continue
		}
		pending = append(pending, "sources/"+id)
		seg := "/sources/" + id
		p := filepath.ToSlash(cp)
		i := strings.LastIndex(p, seg)
		if i < 0 || (len(p) > i+len(seg) && p[i+len(seg)] != '/') {
			continue
		}
		nv, _ := json.Marshal(filepath.Join(home, "sources", id) + filepath.FromSlash(p[i+len(seg):]))
		s["credentials_path"] = nv
		changed = true
	}
	if !changed {
		return pending, nil
	}
	if top["sources"], err = json.Marshal(list); err != nil {
		return nil, err
	}
	if b, err = json.MarshalIndent(top, "", "  "); err != nil {
		return nil, err
	}
	return pending, os.WriteFile(path, append(b, '\n'), 0o644)
}
