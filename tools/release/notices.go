package main

import (
	"debug/buildinfo"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// noticesName 是包内第三方许可证说明的文件名。
const noticesName = "THIRD_PARTY_NOTICES"

var licenseFile = regexp.MustCompile(`(?i)^(licen[cs]e|copying|notice|patents)`)

// writeNotices 按实际发布的内容生成第三方许可证说明：Go 标准库、链接进包内二进制的 Go 模块、
// 嵌进 Web 的 npm 生产依赖（package-lock 里非 dev 的条目）。任一依赖找不到许可证原文就失败。
func (c Config) writeNotices(dir string, bins []string) error {
	var b strings.Builder
	b.WriteString("APA is released under the MIT License (see LICENSE). This package also contains the third-party software below.\n")
	add := func(title, src string) error {
		entries, err := os.ReadDir(src)
		if err != nil {
			return fmt.Errorf("%s: %w", title, err)
		}
		found := false
		for _, e := range entries {
			if e.IsDir() || !licenseFile.MatchString(e.Name()) {
				continue
			}
			text, err := os.ReadFile(filepath.Join(src, e.Name()))
			if err != nil {
				return fmt.Errorf("%s: %w", title, err)
			}
			fmt.Fprintf(&b, "\n%s\n%s — %s\n%s\n\n%s\n", strings.Repeat("=", 72), title, e.Name(), strings.Repeat("=", 72), strings.TrimSpace(string(text)))
			found = true
		}
		if !found {
			return fmt.Errorf("%s: no license file in %s", title, src)
		}
		return nil
	}

	out, err := c.output("go", "env", "GOROOT")
	if err != nil {
		return err
	}
	goroot := strings.TrimSpace(string(out))
	if _, err := os.Stat(filepath.Join(goroot, "LICENSE")); err != nil {
		goroot = filepath.Dir(goroot) // 有的发行方式把 LICENSE 放在 GOROOT 上一层
	}
	if err := add("Go standard library and runtime", goroot); err != nil {
		return err
	}

	mods := map[string]string{} // path -> version
	for _, bin := range bins {
		info, err := buildinfo.ReadFile(bin)
		if err != nil {
			return err
		}
		for _, d := range info.Deps {
			mods[d.Path] = d.Version
		}
	}
	for _, p := range sortedKeys(mods) {
		out, err := c.output("go", "list", "-m", "-f", "{{.Dir}}", p+"@"+mods[p])
		if err != nil {
			return fmt.Errorf("locate module %s: %w", p, err)
		}
		if err := add("Go module "+p+" "+mods[p], strings.TrimSpace(string(out))); err != nil {
			return err
		}
	}

	data, err := os.ReadFile(filepath.Join(c.Root, "web", "package-lock.json"))
	if err != nil {
		return err
	}
	var lock struct {
		Packages map[string]struct {
			Version, License string
			Dev              bool
		}
	}
	if err := json.Unmarshal(data, &lock); err != nil {
		return fmt.Errorf("web/package-lock.json: %w", err)
	}
	for _, k := range sortedKeys(lock.Packages) {
		p := lock.Packages[k]
		if k == "" || p.Dev {
			continue
		}
		name := k[strings.LastIndex(k, "node_modules/")+len("node_modules/"):]
		if err := add(fmt.Sprintf("npm package %s %s (%s)", name, p.Version, p.License), filepath.Join(c.Root, "web", filepath.FromSlash(k))); err != nil {
			return err
		}
	}
	return os.WriteFile(filepath.Join(dir, noticesName), []byte(b.String()), 0o644)
}

// output 在仓库根运行命令并返回 stdout。
func (c Config) output(name string, args ...string) ([]byte, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir, cmd.Stderr = c.Root, c.Log
	return cmd.Output()
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
