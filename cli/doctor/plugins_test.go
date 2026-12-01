package doctor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	kdoctor "github.com/xiaohei-info/awesome-personal-agent/kernel/doctor"
)

// 插件链接没指向本版安装目录（源码检出或旧版本）时宿主插件给警告并给切换命令；都指向本版时为 OK；没按版本装过插件时不查。
func TestDoctorPluginLinksMatchThisVersion(t *testing.T) {
	dir := t.TempDir()
	root, checkout := filepath.Join(dir, "share", "apa", "plugins"), filepath.Join(dir, "checkout", "plugins", "hermes")
	cur := filepath.Join(root, "0.2.0-abc1234")
	var links []string
	for _, name := range []string{"core", "tools"} {
		must(t, os.MkdirAll(filepath.Join(cur, "hermes", name), 0o755))
		must(t, os.MkdirAll(filepath.Join(checkout, name), 0o755))
		link := filepath.Join(dir, "hermes-plugins", "apa-"+name)
		must(t, os.MkdirAll(filepath.Dir(link), 0o755))
		must(t, os.Symlink(filepath.Join(cur, "hermes", name), link))
		links = append(links, link)
	}
	e := newEnv(t)
	in := e.sealed()
	in.Plugins = cur
	if hp := find(t, Run(bg, in), kdoctor.HostPlugin); len(hp.Details) != 0 {
		t.Fatalf("no links file, nothing to check: %+v", hp)
	}
	must(t, os.WriteFile(filepath.Join(root, "links"), []byte(strings.Join(links, "\n")+"\n"), 0o644))
	r := Run(bg, in)
	hp := find(t, r, kdoctor.HostPlugin)
	if hp.Status != kdoctor.OK || len(hp.Details) != 1 || hp.Details[0].Code != kdoctor.CodeHostPluginsCurrent || !r.OK {
		t.Fatalf("current: %+v", hp)
	}
	// 一条链接退回源码检出：警告，给本版的切换命令。
	must(t, os.Remove(links[1]))
	must(t, os.Symlink(filepath.Join(checkout, "tools"), links[1]))
	hp = find(t, Run(bg, in), kdoctor.HostPlugin)
	d := hp.Details[0]
	if hp.Status != kdoctor.Warning || hp.Code != kdoctor.CodeHostAttention || d.Code != kdoctor.CodeHostPluginsStale ||
		!strings.Contains(d.Why, links[1]) || strings.Contains(d.Why, links[0]) || !strings.Contains(d.Next, "sh "+filepath.Join(cur, "hermes", "install.sh")+" --if-linked") {
		t.Fatalf("stale: %+v", hp)
	}
}

// Alma 的链接是插件目录里的四个子链接加 bin 下指向嵌套文件的 alma-headless-run：都指向本版为 OK；
// 退回源码检出时切换命令按有 install.sh 的那一级取宿主名（alma），不取嵌套的上一级（headless）。
func TestDoctorPluginLinksNestedAlmaTargets(t *testing.T) {
	dir := t.TempDir()
	root, checkout := filepath.Join(dir, "share", "apa", "plugins"), filepath.Join(dir, "checkout", "plugins", "alma")
	cur := filepath.Join(root, "0.2.0-abc1234")
	for _, base := range []string{filepath.Join(cur, "alma"), checkout} {
		must(t, os.MkdirAll(filepath.Join(base, "lib"), 0o755))
		must(t, os.MkdirAll(filepath.Join(base, "headless"), 0o755))
		for _, f := range []string{"install.sh", "manifest.json", "main.mjs", "headless/alma-headless-run"} {
			must(t, os.WriteFile(filepath.Join(base, f), nil, 0o755))
		}
	}
	plugin, bin := filepath.Join(dir, "alma", "plugins", "apa-alma"), filepath.Join(dir, "bin", "alma-headless-run")
	must(t, os.MkdirAll(plugin, 0o755))
	must(t, os.MkdirAll(filepath.Dir(bin), 0o755))
	targets := map[string]string{bin: "headless/alma-headless-run"}
	for _, name := range []string{"manifest.json", "main.mjs", "lib", "headless"} {
		targets[filepath.Join(plugin, name)] = name
	}
	var links []string
	for link, rel := range targets {
		must(t, os.Symlink(filepath.Join(cur, "alma", rel), link))
		links = append(links, link)
	}
	must(t, os.WriteFile(filepath.Join(root, "links"), []byte(strings.Join(links, "\n")+"\n"), 0o644))
	e := newEnv(t)
	in := e.sealed()
	in.Plugins = cur
	if hp := find(t, Run(bg, in), kdoctor.HostPlugin); hp.Status != kdoctor.OK || hp.Details[0].Code != kdoctor.CodeHostPluginsCurrent {
		t.Fatalf("current: %+v", hp)
	}
	must(t, os.Remove(bin))
	must(t, os.Symlink(filepath.Join(checkout, "headless", "alma-headless-run"), bin))
	d := find(t, Run(bg, in), kdoctor.HostPlugin).Details[0]
	want := "sh " + filepath.Join(cur, "alma", "install.sh") + " --if-linked"
	if d.Code != kdoctor.CodeHostPluginsStale || !strings.Contains(d.Why, bin) || !strings.HasPrefix(d.Next, want+";") {
		t.Fatalf("stale: %+v", d)
	}
}
